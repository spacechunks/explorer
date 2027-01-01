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

package worker

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/riverqueue/river"
	"github.com/spacechunks/explorer/controlplane/blob"
	"github.com/spacechunks/explorer/controlplane/chunk"
	"github.com/spacechunks/explorer/controlplane/job"
	"github.com/spacechunks/explorer/controlplane/serverapi"
	"github.com/spacechunks/explorer/controlplane/serverconfig"
	"github.com/spacechunks/explorer/internal/file"
	"github.com/spacechunks/explorer/internal/image"
	"github.com/spacechunks/explorer/internal/resource"
	"github.com/spacechunks/explorer/internal/tarhelper"
	imagev1 "github.com/spacechunks/image/v1"
	"go.opentelemetry.io/otel/trace"
)

type CreateImageWorkerConfig struct {
	ImagePlatform string

	// ImageStatusCheckInterval is how often the server api is polled for
	// the uploaded image's state while waiting for it to become ready.
	ImageStatusCheckInterval time.Duration
}

type CreateImageWorker struct {
	logger *slog.Logger
	river.WorkerDefaults[job.CreateImage]
	repo         chunk.Repository
	store        blob.S3Store
	imgService   image.Service
	jobClient    job.Client
	cfg          CreateImageWorkerConfig
	serverClient serverapi.Client
}

func NewCreateImageWorker(
	logger *slog.Logger,
	repo chunk.Repository,
	imgSvc image.Service,
	jobClient job.Client,
	store blob.S3Store,
	cfg CreateImageWorkerConfig,
	serverClient serverapi.Client,
) *CreateImageWorker {
	return &CreateImageWorker{
		logger:       logger,
		repo:         repo,
		store:        store,
		imgService:   imgSvc,
		jobClient:    jobClient,
		cfg:          cfg,
		serverClient: serverClient,
	}
}

func (w *CreateImageWorker) Work(ctx context.Context, riverJob *river.Job[job.CreateImage]) (ret error) {
	span := trace.SpanFromContext(ctx)
	span.AddLink(trace.Link{
		SpanContext: riverJob.Args.SpanContext.OTel(),
	})

	ref := fmt.Sprintf("%s/%s:base", riverJob.Args.OCIRegistry, riverJob.Args.FlavorVersionID)

	w.logger.InfoContext(ctx, "building image",
		"chunk_id", riverJob.Args.ChunkID,
		"chunk_name", riverJob.Args.ChunkName,
		"flavor_id", riverJob.Args.FlavorID,
		"flavor_name", riverJob.Args.FlavorName,
		"ref", ref,
	)

	defer func() {
		if ret == nil {
			return
		}

		w.logger.Error(
			"job failed",
			"chunk_id", riverJob.Args.ChunkID,
			"chunk_name", riverJob.Args.ChunkName,
			"flavor_id", riverJob.Args.FlavorID,
			"flavor_name", riverJob.Args.FlavorName,
			"err", ret,
		)

		// we only want to update the job to failed
		// once we exhausted all attempts.
		if riverJob.Attempt < riverJob.MaxAttempts {
			return
		}

		if err := w.repo.UpdateFlavorVersionBuildStatus(
			ctx,
			riverJob.Args.FlavorVersionID,
			resource.FlavorVersionBuildStatusBuildImageFailed,
		); err != nil {
			w.logger.ErrorContext(ctx, "failed to update flavor version build status", "err", err)
		}
	}()

	if err := riverJob.Args.Validate(); err != nil {
		return fmt.Errorf("validate args: %w", err)
	}

	version, err := w.repo.FlavorVersionByID(ctx, riverJob.Args.FlavorVersionID)
	if err != nil {
		return fmt.Errorf("flavor version: %w", err)
	}

	images, err := w.serverClient.ListImages(ctx)
	if err != nil {
		return fmt.Errorf("list images: %w", err)
	}

	// an image is uniquely identified by having its name set to the flavor
	// version id it was built for, so if one already exists we reuse it
	// instead of creating a duplicate.
	idx := slices.IndexFunc(images, func(i serverapi.Image) bool {
		return i.Name == riverJob.Args.FlavorVersionID
	})

	var img serverapi.Image
	if idx != -1 {
		img = images[idx]
	} else {
		img, err = w.serverClient.CreateImage(ctx, riverJob.Args.FlavorVersionID, map[string]string{
			"explorer.chunks.space/flavor-version-id": riverJob.Args.FlavorVersionID,
			"explorer.chunks.space/flavor-id":         riverJob.Args.FlavorID,
			"explorer.chunks.space/flavor-name":       riverJob.Args.FlavorName,
			"explorer.chunks.space/chunk-name":        riverJob.Args.ChunkName,
			"explorer.chunks.space/chunk-id":          riverJob.Args.ChunkID,
		})
		if err != nil {
			return fmt.Errorf("create image: %w", err)
		}
	}

	if err := w.repo.UpdateFlavorVersionImageID(ctx, riverJob.Args.FlavorVersionID, img.ID); err != nil {
		return fmt.Errorf("set image id: %w", err)
	}

	var (
		rootDir       = fmt.Sprintf("/tmp/%d", riverJob.ID)
		filesDir      = rootDir + "/files"
		serverRootDir = filesDir + "/opt/paper"
	)

	defer func() {
		if err := os.RemoveAll(rootDir); err != nil {
			w.logger.ErrorContext(
				ctx,
				"failed to remove files",
				"flavor_version_id", riverJob.Args.FlavorVersionID,
				"river_job_id", riverJob.ID,
				"err", err,
			)
		}
	}()

	if err := os.MkdirAll(serverRootDir, os.ModePerm); err != nil {
		return fmt.Errorf("create server root dir: %w", err)
	}

	tb, err := os.Create(rootDir + "/changeset.tar.gz")
	if err != nil {
		return fmt.Errorf("open file: %w", err)
	}

	defer tb.Close()

	serverTarFile, err := os.Create(rootDir + "/server.tar.gz")
	if err != nil {
		return fmt.Errorf("open server file: %w", err)
	}

	defer serverTarFile.Close()

	if err := w.store.WriteTo(ctx, blob.ServerKey(riverJob.Args.ServerVersion), serverTarFile); err != nil {
		return fmt.Errorf("write server: %w", err)
	}

	if _, err := serverTarFile.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("seek: %w", err)
	}

	// the server tarball contains server.jar and, optionally, plugin files
	// under plugins/, both already relative to the server root, so they can
	// be untarred directly into serverRootDir.
	if _, err := tarhelper.Untar(serverTarFile, serverRootDir); err != nil {
		return fmt.Errorf("untar server: %w", err)
	}

	if err := w.store.WriteTo(ctx, blob.ChangeSetKey(version.ID), tb); err != nil {
		return fmt.Errorf("write tarball: %w", err)
	}

	if _, err := tb.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("seek: %w", err)
	}

	// the server root dir we use in our base image is /opt/paper
	// so all files should be located right there.
	paths, err := tarhelper.Untar(tb, serverRootDir)
	if err != nil {
		return fmt.Errorf("untar files: %w", err)
	}

	if err := w.upload(ctx, paths); err != nil {
		return fmt.Errorf("upload files: %w", err)
	}

	if err := w.downloadMissing(ctx, serverRootDir, version.FileHashes, paths); err != nil {
		return fmt.Errorf("download missing: %w", err)
	}

	rt, err := os.OpenRoot(serverRootDir)
	if err != nil {
		return fmt.Errorf("open root: %w", err)
	}

	defer rt.Close()

	if err := serverconfig.SanitizeConfigs(rt); err != nil {
		return fmt.Errorf("sanitize configs: %w", err)
	}

	imageFile, err := os.OpenFile(rootDir+"/image.tar.zst", os.O_CREATE|os.O_TRUNC|os.O_RDWR, os.ModePerm)
	if err != nil {
		return fmt.Errorf("open image.tar.zst: %w", err)
	}

	defer imageFile.Close()

	imageCfg := imagev1.Config{
		Platform: riverJob.Args.ServerVersion, // ugly, but good enough for now
		CMD: []string{
			"java",
			"-jar",
			"server.jar",
		},
		Version:   riverJob.Args.ServerVersion,
		Created:   time.Now().Format(time.RFC3339),
		CreatedBy: "chunk-explorer-control-plane",
		Labels: map[string]any{
			"explorer.chunks.space/flavor-version-id": riverJob.Args.FlavorVersionID,
			"explorer.chunks.space/flavor-id":         riverJob.Args.FlavorID,
			"explorer.chunks.space/flavor-name":       riverJob.Args.FlavorName,
			"explorer.chunks.space/chunk-name":        riverJob.Args.ChunkName,
			"explorer.chunks.space/chunk-id":          riverJob.Args.ChunkID,
		},
	}

	if err := imagev1.FromDirectory(serverRootDir, imageFile, imageCfg); err != nil {
		return fmt.Errorf("create image: %w", err)
	}

	// if we reused an already uploaded image, there is nothing left to do.
	if img.State != serverapi.ImageStateCreated {
		if _, err := imageFile.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("seek image file: %w", err)
		}

		if err := w.serverClient.UploadImage(ctx, img.ID, "image.tar.zst", imageFile); err != nil {
			return fmt.Errorf("upload image: %w", err)
		}

		if err := w.waitForImageCreated(ctx, img.ID); err != nil {
			return err
		}
	}

	if err := w.repo.UpdateFlavorVersionBuildStatus(
		ctx,
		riverJob.Args.FlavorVersionID,
		resource.FlavorVersionBuildStatusCompleted,
	); err != nil {
		return fmt.Errorf("flavor version build status: %w", err)
	}

	return nil
}

func (w *CreateImageWorker) Timeout(*river.Job[job.CreateImage]) time.Duration {
	// hetzner is somewhat slow, so the default timeout fo 1m is not enough
	return 10 * time.Minute // TODO: configurable
}

func (w *CreateImageWorker) waitForImageCreated(ctx context.Context, imageID string) error {
	ticker := time.NewTicker(w.cfg.ImageStatusCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			img, err := w.serverClient.GetImage(ctx, imageID)
			if err != nil {
				w.logger.ErrorContext(ctx, "failed to get image status", "image_id", imageID, "err", err)
				continue
			}

			switch img.State {
			case serverapi.ImageStateCreated:
				return nil
			case serverapi.ImageStateError:
				w.logger.ErrorContext(ctx, "image entered error state", "image_id", imageID)
				return fmt.Errorf("image %s entered error state", imageID)
			default:
				// still processing (upload_pending), keep polling
			}
		}
	}
}

func (w *CreateImageWorker) upload(ctx context.Context, filePaths []string) error {
	objs := make([]blob.Object, 0)

	for _, p := range filePaths {
		obj, err := blob.NewFromFile(p)
		if err != nil {
			return fmt.Errorf("new object: %w", err)
		}

		objs = append(objs, obj)
	}

	// store will check if there are any duplicates
	if err := w.store.PutBlob(ctx, blob.CASKeyPrefix, objs); err != nil {
		return fmt.Errorf("upload objects: %w", err)
	}

	return nil
}

func (w *CreateImageWorker) downloadMissing(ctx context.Context, dest string, all []file.Hash, have []string) error {
	var (
		want    = make([]file.Hash, 0)
		cleaned = make(map[string]struct{}, len(have))
	)

	for _, s := range have {
		// strip out /tmp/123/opt/paper/ from /tmp/123/opt/paper/plugins/test.jar
		// so we are left with plugins/test.jar. this is needed, so we can do
		// a simple == check when comparing paths later.
		cleaned[strings.Replace(s, dest+"/", "", 1)] = struct{}{}
	}

	for _, fh := range all {
		if _, ok := cleaned[fh.Path]; !ok {
			want = append(want, fh)
		}
	}

	for _, wantHash := range want {
		path := filepath.Join(dest, wantHash.Path)

		if err := os.MkdirAll(filepath.Dir(path), 0777); err != nil {
			return fmt.Errorf("mkdir %s: %w", path, err)
		}

		f, err := os.Create(path)
		if err != nil {
			return fmt.Errorf("create file: %w", err)
		}

		if err := w.store.WriteTo(ctx, blob.CASKeyPrefix+"/"+wantHash.Hash, f); err != nil {
			return fmt.Errorf("write file (%s/%s): %w", wantHash.Path, wantHash.Hash, err)
		}
	}

	return nil
}
