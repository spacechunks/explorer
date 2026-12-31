/*
 Explorer Platform, a platform for hosting and discovering Minecraft servers.
 Copyright (C) 2024 Yannic Rieger <oss@76k.io>

 This program is free software: you can redistribute it and/or modify
 it under the terms of the GNU Affero General Public License as published by
 the Free Software Foundation, either version 3 of the License, or
 (at your option) any later version.

 This program is distributed in the hope that it will be useful,
 but WITHOUT ANY WARRANTY; without even the implied warranty of
 MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 GNU Affero General Public License for more details.

 You should have received a copy of the GNU Affero General Public License
 along with this program.  If not, see <https://www.gnu.org/licenses/>.
*/

package controlplane

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awscfg "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/hashicorp/go-multierror"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/lestrrat-go/httprc/v3"
	"github.com/lestrrat-go/jwx/v4/jwt"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"
	chunkv1alpha1 "github.com/spacechunks/explorer/api/chunk/v1alpha1"
	instancev1alpha1 "github.com/spacechunks/explorer/api/instance/v1alpha1"
	checkpointv1alpha1 "github.com/spacechunks/explorer/api/platformd/checkpoint/v1alpha1"
	userv1alpha1 "github.com/spacechunks/explorer/api/user/v1alpha1"
	"github.com/spacechunks/explorer/controlplane/authz"
	"github.com/spacechunks/explorer/controlplane/blob"
	"github.com/spacechunks/explorer/controlplane/chunk"
	"github.com/spacechunks/explorer/controlplane/contextkey"
	cperrs "github.com/spacechunks/explorer/controlplane/errors"
	"github.com/spacechunks/explorer/controlplane/instance"
	"github.com/spacechunks/explorer/controlplane/job"
	"github.com/spacechunks/explorer/controlplane/node"
	"github.com/spacechunks/explorer/controlplane/postgres"
	"github.com/spacechunks/explorer/controlplane/serverapi"
	"github.com/spacechunks/explorer/controlplane/user"
	"github.com/spacechunks/explorer/controlplane/worker"
	"github.com/spacechunks/explorer/internal/image"
	"github.com/spacechunks/explorer/internal/instr"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/exaring/otelpgx"
	"github.com/riverqueue/rivercontrib/otelriver"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"

	"buf.build/go/protovalidate"

	"github.com/jwx-go/jwkfetch/v4"

	protovalidatemw "github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/protovalidate"
)

type Server struct {
	logger *slog.Logger
	cfg    Config
	stopCh chan struct{}
}

func NewServer(logger *slog.Logger, cfg Config) *Server {
	return &Server{
		logger: logger,
		cfg:    cfg,
		stopCh: make(chan struct{}),
	}
}

func (s *Server) Run(ctx context.Context) error {
	shutdown, err := instr.SetupOTel(ctx, "control-plane", s.cfg.DisableTracing)
	if err != nil {
		return fmt.Errorf("setup otel: %w", err)
	}

	defer func() {
		if err := shutdown(ctx); err != nil {
			s.logger.Warn("error shutting down otel", "err", err)
		}
	}()

	jwksCache, err := jwkfetch.NewCache(ctx, httprc.NewClient())
	if err != nil {
		return fmt.Errorf("new jwks cache: %w", err)
	}
	defer jwksCache.Shutdown(ctx)

	if err := jwksCache.Register(ctx, s.cfg.OAuthJWKSURL, jwkfetch.WithMinInterval(5*time.Minute)); err != nil {
		return fmt.Errorf("register jwks url: %w", err)
	}

	pgxCfg, err := pgxpool.ParseConfig(s.cfg.DBConnString)
	if err != nil {
		return fmt.Errorf("parse pgx cfg: %w", err)
	}

	pgxCfg.ConnConfig.Tracer = otelpgx.NewTracer()

	pool, err := pgxpool.NewWithConfig(ctx, pgxCfg)
	if err != nil {
		return fmt.Errorf("connect to database: %w", err)
	}

	s3cfg, err := awscfg.LoadDefaultConfig(
		ctx,
		awscfg.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(s.cfg.AccessKey, s.cfg.SecretKey, ""),
		),
		awscfg.WithResponseChecksumValidation(aws.ResponseChecksumValidationWhenRequired),
	)
	if err != nil {
		return fmt.Errorf("aws config: %w", err)
	}

	var (
		s3client = s3.NewFromConfig(s3cfg, func(o *s3.Options) {
			o.UsePathStyle = s.cfg.UsePathStyle
		})
		db         = postgres.NewDB(s.logger, pool)
		blobStore  = blob.NewS3Store(s.cfg.Bucket, s3client, s3.NewPresignClient(s3client))
		imgService = image.NewService(s.logger, s.cfg.OCIRegistryUser, s.cfg.OCIRegistryPass, s.cfg.ImageCacheDir)
	)

	serverClient := serverapi.NewClient(s.cfg.ServerAPIEndpoint)

	riverClient, err := CreateRiverClient(
		s.logger,
		db,
		imgService,
		blobStore,
		pool,
		db,
		db,
		s.cfg.ResourcePackBuildInterval,
		s.cfg.ArchiveInterval,
		s.cfg.CheckInstancesInterval,
		worker.CreateImageWorkerConfig{
			ImagePlatform:            s.cfg.ImagePlatform,
			ImageStatusCheckInterval: s.cfg.ImageStatusCheckInterval,
		},
		worker.CreateCheckpointWorkerConfig{
			Timeout:             s.cfg.CheckpointJobTimeout,
			StatusCheckInterval: s.cfg.CheckpointStatusCheckInterval,
		},
		worker.CreateResourcePackWorkerConfig{
			WorkingDir:        s.cfg.ResourcePackWorkingDir,
			PackTemplateKey:   s.cfg.ResourcePackTemplateKey,
			ItemTemplatePath:  s.cfg.ResourcePackItemTemplatePath,
			ModelTemplatePath: s.cfg.ResourcePackModelTemplatePath,
			ModelDir:          s.cfg.ResourcePackModelDir,
			ItemDir:           s.cfg.ResourcePackItemDir,
			TextureDir:        s.cfg.ResourcePackTextureDir,
		},
		worker.CreateInstanceWorkerConfig{
			Timeout:             s.cfg.InstanceJobTimeout,
			StatusCheckInterval: s.cfg.InstanceStatusCheckInterval,
		},
		serverClient,
		db,
		db,
	)
	if err != nil {
		return fmt.Errorf("create river client: %w", err)
	}

	db.SetRiverClient(riverClient)

	validator, err := protovalidate.New()
	if err != nil {
		return fmt.Errorf("create validator: %w", err)
	}

	insService, err := instance.NewService(s.logger, db, db, db, db)
	if err != nil {
		return fmt.Errorf("instance service: %w", err)
	}

	userService, err := user.NewService(db)
	if err != nil {
		return fmt.Errorf("user service: %w", err)
	}

	chunkService, err := chunk.NewService(
		s.logger.With("component", "chunk-service"),
		db,
		db,
		blobStore,
		authz.NewRuleEvaluator(db),
		chunk.Config{
			Registry:                     s.cfg.OCIRegistry,
			Bucket:                       s.cfg.Bucket,
			PresignedURLExpiry:           s.cfg.PresignedURLExpiry,
			ThumbnailMaxSizeKB:           s.cfg.ThumbnailMaxSizeKB,
			ChangesetTarballMaxSizeBytes: s.cfg.ChangeSetTarballMaxSizeBytes,
		},
		db,
	)
	if err != nil {
		return fmt.Errorf("chunk service: %w", err)
	}

	var (
		grpcServer = grpc.NewServer(
			grpc.Creds(insecure.NewCredentials()),
			grpc.StatsHandler(otelgrpc.NewServerHandler()),
			grpc.ChainUnaryInterceptor(
				protovalidatemw.UnaryServerInterceptor(validator),
				errorInterceptor(s.logger),
				authInterceptor(s.logger, s.cfg.OAuthIssuer, s.cfg.OAuthAllowedAudience, s.cfg.OAuthJWKSURL, jwksCache),
				traceParentInterceptor(s.logger),
			),
		)

		userServer  = user.NewServer(userService)
		chunkServer = chunk.NewServer(chunkService)
		insServer   = instance.NewServer(insService)
	)

	instancev1alpha1.RegisterInstanceServiceServer(grpcServer, insServer)
	chunkv1alpha1.RegisterChunkServiceServer(grpcServer, chunkServer)
	userv1alpha1.RegisterUserServiceServer(grpcServer, userServer)

	if err := riverClient.Start(ctx); err != nil {
		return fmt.Errorf("start river client: %w", err)
	}

	lis, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}

	g := multierror.Group{}
	g.Go(func() error {
		if err := grpcServer.Serve(lis); err != nil {
			s.Stop()
			return fmt.Errorf("failed to serve mgmt server: %w", err)
		}
		return nil
	})

	<-s.stopCh

	// add stop-related code below

	grpcServer.GracefulStop()

	if err := riverClient.Stop(ctx); err != nil {
		s.logger.ErrorContext(ctx, "failed to stop river client", "err", err)
	}

	return g.Wait().ErrorOrNil()
}

func (s *Server) Stop() {
	s.stopCh <- struct{}{}
}

func authInterceptor(
	logger *slog.Logger,
	issuer string,
	allowedAudience string,
	jwksURL string,
	jwksCache *jwkfetch.Cache,
) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		// these endpoints do not need authn/authz (as of now)
		if strings.HasSuffix(info.FullMethod, "InstanceService/GetInstance") ||
			strings.HasSuffix(info.FullMethod, "InstanceService/ListInstances") ||
			strings.HasSuffix(info.FullMethod, "InstanceService/DiscoverInstances") ||
			strings.HasSuffix(info.FullMethod, "InstanceService/ReceiveInstanceStatusReports") {
			return handler(ctx, req)
		}

		md, ok := metadata.FromIncomingContext(ctx)
		if !ok {
			return nil, status.Errorf(codes.InvalidArgument, "missing metadata")
		}

		vals := md.Get("authorization")
		if len(vals) == 0 {
			return nil, cperrs.ErrAuthHeaderMissing
		}

		set, err := jwksCache.CachedSet(jwksURL)
		if err != nil {
			return nil, fmt.Errorf("looking up set: %w", err)
		}

		//fmt.Println(vals[0])

		tok, err := jwt.Parse(
			[]byte(vals[0]),
			jwt.WithKeySet(set),
			jwt.WithValidate(true),
			jwt.WithIssuer(issuer),
			jwt.WithAudience(allowedAudience),
		)
		if err != nil {
			logger.Error("failed to validate token", "err", err)
			return nil, cperrs.ErrInvalidToken
		}

		sub, err := jwt.Get[string](tok, jwt.SubjectKey)
		if err != nil {
			logger.Error("failed to get user id", "err", err)
			return nil, cperrs.ErrInvalidToken
		}

		ctx = context.WithValue(ctx, contextkey.ActorIDPID, sub)

		return handler(ctx, req)
	}
}

func errorInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		resp, err := handler(ctx, req)
		if err != nil {
			if e, ok := errors.AsType[cperrs.Error](err); ok {
				return nil, e.GRPCStatus().Err()
			}

			logger.ErrorContext(
				ctx,
				"internal service error occurred",
				"method", info.FullMethod,
				"err", err,
			)

			return nil, status.Error(codes.Internal, "internal service error occurred")
		}
		return resp, nil
	}
}

func traceParentInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		spanCtx := trace.SpanFromContext(ctx).SpanContext()
		if !spanCtx.IsValid() {
			return handler(ctx, req)
		}

		var (
			traceID    = spanCtx.TraceID().String()
			spanID     = spanCtx.SpanID().String()
			traceFlags = spanCtx.TraceFlags()
			header     = metadata.Pairs("traceparent", fmt.Sprintf("00-%s-%s-%02x", traceID, spanID, traceFlags))
		)

		if err := grpc.SetHeader(ctx, header); err != nil {
			logger.Error("failed to set trace header", "err", err)
		}

		return handler(ctx, req)
	}
}

type fixedRetryPolicy struct {
	delay time.Duration
}

func (p *fixedRetryPolicy) NextRetry(_ *rivertype.JobRow) time.Time {
	return time.Now().Add(p.delay)
}

func CreateRiverClient(
	logger *slog.Logger,
	chunkRepo chunk.Repository,
	imgService image.Service,
	blobStore blob.S3Store,
	pool *pgxpool.Pool,
	nodeRepo node.Repository,
	jobClient job.Client,
	packBuildInterval time.Duration,
	archiveInterval time.Duration,
	checkInstancesInterval time.Duration,
	imgWorkerCfg worker.CreateImageWorkerConfig,
	checkWorkerCfg worker.CreateCheckpointWorkerConfig,
	packWorkerCfg worker.CreateResourcePackWorkerConfig,
	insWorkerCfg worker.CreateInstanceWorkerConfig,
	serverClient serverapi.Client,
	insRepo instance.Repository,
	archiveRepo chunk.ArchiveRepository,
) (*river.Client[pgx.Tx], error) {
	workers := river.NewWorkers()

	imgWorker := worker.NewCreateImageWorker(
		logger.With("component", "image-worker"),
		chunkRepo,
		imgService,
		jobClient,
		blobStore,
		imgWorkerCfg,
		serverClient,
	)

	if err := river.AddWorkerSafely[job.CreateImage](workers, imgWorker); err != nil {
		return nil, fmt.Errorf("add create image worker: %w", err)
	}

	checkWorker := worker.NewCheckpointWorker(
		logger.With("component", "checkpoint-worker"),
		createCheckpointClient,
		nodeRepo,
		chunkRepo,
		checkWorkerCfg,
	)

	if err := river.AddWorkerSafely[job.CreateCheckpoint](workers, checkWorker); err != nil {
		return nil, fmt.Errorf("add create checkpoint worker: %w", err)
	}

	packWorker := worker.NewCreateResourcePackWorker(
		logger.With("component", "resource-pack-worker"),
		blobStore,
		chunkRepo,
		packWorkerCfg,
	)

	if err := river.AddWorkerSafely[job.CreateResourcePack](workers, packWorker); err != nil {
		return nil, fmt.Errorf("add create checkpoint worker: %w", err)
	}

	insWorker := worker.NewCreateInstanceWorker(
		logger.With("component", "instance-worker"),
		insRepo,
		chunkRepo,
		serverClient,
		insWorkerCfg,
	)

	if err := river.AddWorkerSafely[job.CreateInstance](workers, insWorker); err != nil {
		return nil, fmt.Errorf("add create instance worker: %w", err)
	}

	archiveWorker := worker.NewArchiveWorker(
		logger.With("component", "archive-worker"),
		chunkRepo,
		insRepo,
		archiveRepo,
	)

	if err := river.AddWorkerSafely[job.Archive](workers, archiveWorker); err != nil {
		return nil, fmt.Errorf("add create archive worker: %w", err)
	}

	checkInsWorker := worker.NewCheckInstancesWorker(
		logger.With("component", "check-instances-worker"),
		insRepo,
		serverClient,
	)

	if err := river.AddWorkerSafely[job.CheckInstances](workers, checkInsWorker); err != nil {
		return nil, fmt.Errorf("add check instances worker: %w", err)
	}

	riverClient, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Queues: map[string]river.QueueConfig{
			river.QueueDefault: {
				MaxWorkers: 10,
			},
		},
		PeriodicJobs: []*river.PeriodicJob{
			river.NewPeriodicJob(river.PeriodicInterval(packBuildInterval), func() (river.JobArgs, *river.InsertOpts) {
				return job.CreateResourcePack{}, nil
			}, &river.PeriodicJobOpts{RunOnStart: true}),
			river.NewPeriodicJob(river.PeriodicInterval(archiveInterval), func() (river.JobArgs, *river.InsertOpts) {
				return job.Archive{}, nil
			}, &river.PeriodicJobOpts{RunOnStart: true}),
			river.NewPeriodicJob(river.PeriodicInterval(checkInstancesInterval), func() (river.JobArgs, *river.InsertOpts) {
				return job.CheckInstances{}, nil
			}, &river.PeriodicJobOpts{RunOnStart: true}),
		},
		Workers:     workers,
		Logger:      logger.With("component", "river"),
		MaxAttempts: 5, // TODO: configurable
		RetryPolicy: &fixedRetryPolicy{
			delay: time.Second * 5, // TODO: configurable
		},
		Middleware: []rivertype.Middleware{
			otelriver.NewMiddleware(&otelriver.MiddlewareConfig{
				EnableWorkSpanJobKindSuffix: true,
			}),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("river client: %w", err)
	}

	return riverClient, nil
}

func createCheckpointClient(host string) (checkpointv1alpha1.CheckpointServiceClient, error) {
	conn, err := grpc.NewClient(host, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}
	return checkpointv1alpha1.NewCheckpointServiceClient(conn), nil
}
