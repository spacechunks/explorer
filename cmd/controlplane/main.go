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

package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/hashicorp/go-multierror"
	"github.com/peterbourgon/ff/v3"
	"github.com/spacechunks/explorer/controlplane"
	"github.com/spacechunks/explorer/controlplane/postgres/migrations"
	"github.com/spacechunks/explorer/internal/instr"
)

func main() {
	var (
		logger = slog.New(
			&instr.OTelSlogHandler{
				Handler: slog.NewJSONHandler(os.Stdout, nil),
			},
		)
		fs                       = flag.NewFlagSet("controlplane", flag.ContinueOnError)
		listenAddr               = fs.String("listen-address", ":9012", "address and port the control plane server listens on")                                                                                   //nolint:lll
		pgConnString             = fs.String("postgres-dsn", "", "connection string in the form of postgres://[user[:password]@][netloc][:port][/dbname][?param1=value1&...]")                                    //nolint:lll
		ociRegistry              = fs.String("oci-registry", "", "registry to use to pull and push images")                                                                                                       //nolint:lll
		ociRegistryUser          = fs.String("oci-registry-user", "", "oci registry username used for authentication against configured oci registry")                                                            //nolint:lll
		ociRegistryPass          = fs.String("oci-registry-pass", "", "oci registry password used for authentication against configured oci registry")                                                            //nolint:lll
		imageCacheDir            = fs.String("image-cache-dir", "/tmp/explorer-images", "directory used to cache base image")                                                                                     //nolint:lll
		imagePlatform            = fs.String("image-platform", "linux/amd64", "the platform that will be specified when pulling the base image. must match with all configured platformd hosts e.g. linux/amd64") //nolint:lll
		imageStatusCheckInterval = fs.Duration("image-status-check-interval", 3*time.Second, "how often the server api should be polled for the uploaded image's status")                                         //nolint:lll
		checkJobTimeout          = fs.Duration("checkpoint-job-timeout", 5*time.Minute, "when to abort the checkpointing job")                                                                                    //nolint:lll
		checkStatusCheckInterval = fs.Duration("checkpoint-status-check-interval", 3*time.Second, "how often the status check endpoint for a checkpoint should be called")                                        //nolint:lll
		serverAPIEndpoint        = fs.String("server-api-endpoint", "", "base url of the control plane server api used to manage minigame servers")                                                               //nolint:lll
		instanceJobTimeout       = fs.Duration("instance-job-timeout", 5*time.Minute, "when to abort the create instance job")                                                                                    //nolint:lll
		instanceStatusInterval   = fs.Duration("instance-status-check-interval", 3*time.Second, "how often the server status should be checked while creating an instance")                                       //nolint:lll
		bucket                   = fs.String("bucket", "explorer-data", "bucket to use for storing change sets and backend for content-addressable storage")                                                      //nolint:lll
		accessKey                = fs.String("access-key", "", "access key to use for accessing the bucket")                                                                                                      //nolint:lll
		secretKey                = fs.String("secret-key", "", "secret key to use for accessing the bucket")                                                                                                      //nolint:lll
		presignedURLExpiry       = fs.Duration("presigned-url-expiry", 5*time.Minute, "when to expire the presigned URL")                                                                                         //nolint:lll
		usePathStyle             = fs.Bool("use-path-style", true, "whether to use path style to access the bucket")                                                                                              //nolint:lll
		idpOAuthIssuer           = fs.String("idp-oauth-issuer", "", "issuer to use for token verification")                                                                                                      //nolint:lll
		idpOAuthAllowedAudience  = fs.String("idp-oauth-allowed-audience", "", "audience to use for token verification")
		idpOAuthJWKSURL          = fs.String("idp-oauth-jwks-url", "", "url to fetch keys from for token verification")                                                                             //nolint:lll
		thumbnailMaxSizeKB       = fs.Int("thumbnail-max-size-kb", 1000, "max size a thumbnail can be in kilobytes")                                                                                //nolint:lll
		packCreateInterval       = fs.Duration("resource-pack-create-interval", 5*time.Minute, "in what interval the resource pack will be built and published")                                    //nolint:lll
		packWorkingDir           = fs.String("resource-pack-working-dir", "", "the directory where temporary files will be placed when creating the resource pack")                                 //nolint:lll
		packTemplateKey          = fs.String("resource-pack-template-key", "", "key to the s3 object that is being used as a resource pack basis")                                                  //nolint:lll
		packItemTemplatePath     = fs.String("resource-pack-item-template-path", "", "path inside the resource pack to an item template. e.g. assets/mynamespace/items/_template.json")             //nolint:lll
		packModelTemplatePath    = fs.String("resource-pack-model-template-path", "", "path inside the resource pack to a model tempalte. e.g. assets/mynamespace/models/item/_template.json")      //nolint:lll
		packModelDir             = fs.String("resource-pack-model-dir", "", "path inside the resource pack to the directory where the models will live. e.g. assets/mynamespace/models/item")       //nolint:lll
		packItemDir              = fs.String("resource-pack-item-dir", "", "path inside the resource pack to the directory where the items will live. e.g. assets/mynamespace/items")               //nolint:lll
		packTextureDir           = fs.String("resource-pack-texture-dir", "", "path inside the resource pack to the directory where the textures will live. e.g. assets/mynamespace/textures/item") //nolint:lll
		changeSetTarballMaxSize  = fs.Uint64("change-set-tarball-max-size", 1073741824, "the maximum allowed size in bytes of the change set tarball")                                              //nolint:lll
		archiveInterval          = fs.Duration("archive-interval", 3*time.Minute, "in what interval the deleted chunks and flavors should be archived")                                             //nolint:lll
		checkInstancesInterval   = fs.Duration("check-instances-interval", 3*time.Minute, "in what interval running instances are checked against the server api")                                  //nolint:lll
		disableTracing           = fs.Bool("disable-tracing", false, "disable open telemetry tracing")                                                                                              //nolint:lll
	)
	if err := ff.Parse(fs, os.Args[1:],
		ff.WithEnvVarPrefix("CONTROLPLANE"),
	); err != nil {
		die(logger, "failed to parse config", err)
	}

	if s := os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"); s == "" {
		die(logger, "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT has to be set", nil)
	}

	var (
		cfg = controlplane.Config{
			ListenAddr:                    *listenAddr,
			DBConnString:                  *pgConnString,
			OCIRegistry:                   *ociRegistry,
			OCIRegistryUser:               *ociRegistryUser,
			OCIRegistryPass:               *ociRegistryPass,
			ImageCacheDir:                 *imageCacheDir,
			ImagePlatform:                 *imagePlatform,
			ImageStatusCheckInterval:      *imageStatusCheckInterval,
			CheckpointJobTimeout:          *checkJobTimeout,
			CheckpointStatusCheckInterval: *checkStatusCheckInterval,
			ServerAPIEndpoint:             *serverAPIEndpoint,
			InstanceJobTimeout:            *instanceJobTimeout,
			InstanceStatusCheckInterval:   *instanceStatusInterval,
			Bucket:                        *bucket,
			AccessKey:                     *accessKey,
			SecretKey:                     *secretKey,
			PresignedURLExpiry:            *presignedURLExpiry,
			UsePathStyle:                  *usePathStyle,
			OAuthIssuer:                   *idpOAuthIssuer,
			OAuthAllowedAudience:          *idpOAuthAllowedAudience,
			OAuthJWKSURL:                  *idpOAuthJWKSURL,
			ThumbnailMaxSizeKB:            *thumbnailMaxSizeKB,
			ResourcePackBuildInterval:     *packCreateInterval,
			ResourcePackWorkingDir:        *packWorkingDir,
			ResourcePackTemplateKey:       *packTemplateKey,
			ResourcePackItemTemplatePath:  *packItemTemplatePath,
			ResourcePackModelTemplatePath: *packModelTemplatePath,
			ResourcePackModelDir:          *packModelDir,
			ResourcePackItemDir:           *packItemDir,
			ResourcePackTextureDir:        *packTextureDir,
			ChangeSetTarballMaxSizeBytes:  *changeSetTarballMaxSize,
			ArchiveInterval:               *archiveInterval,
			CheckInstancesInterval:        *checkInstancesInterval,
			DisableTracing:                *disableTracing,
		}
		ctx    = context.Background()
		server = controlplane.NewServer(logger, cfg)
	)

	go func() {
		c := make(chan os.Signal, 1)
		signal.Notify(c, syscall.SIGINT, syscall.SIGTERM)
		s := <-c
		logger.Info("received shutdown signal", "signal", s)
		server.Stop()
	}()

	if err := migrations.Migrate(cfg.DBConnString); err != nil {
		die(logger, "failed to run migrations", err)
	}

	if err := server.Run(ctx); err != nil {
		var multi *multierror.Error
		if errors.As(err, &multi) {
			errs := make([]string, 0, len(multi.WrappedErrors()))
			for _, err := range multi.WrappedErrors() {
				errs = append(errs, err.Error())
			}
			die(logger, "failed to run server", errors.New(strings.Join(errs, ",")))
			return
		}
		die(logger, "failed to run server", err)
	}
}

func die(logger *slog.Logger, msg string, err error) {
	logger.Error(msg, "err", err)
	os.Exit(1)
}
