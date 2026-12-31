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
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"
	"github.com/spacechunks/explorer/controlplane/chunk"
	"github.com/spacechunks/explorer/controlplane/instance"
	"github.com/spacechunks/explorer/controlplane/job"
	"github.com/spacechunks/explorer/controlplane/serverapi"
	"github.com/spacechunks/explorer/internal/resource"
	"go.opentelemetry.io/otel/trace"
)

type CreateInstanceWorkerConfig struct {
	Timeout             time.Duration
	StatusCheckInterval time.Duration
}

type CreateInstanceWorker struct {
	river.WorkerDefaults[job.CreateInstance]

	logger       *slog.Logger
	insRepo      instance.Repository
	chunkRepo    chunk.Repository
	serverClient serverapi.Client
	cfg          CreateInstanceWorkerConfig
}

func NewCreateInstanceWorker(
	logger *slog.Logger,
	insRepo instance.Repository,
	chunkRepo chunk.Repository,
	serverClient serverapi.Client,
	cfg CreateInstanceWorkerConfig,
) *CreateInstanceWorker {
	return &CreateInstanceWorker{
		logger:       logger,
		insRepo:      insRepo,
		chunkRepo:    chunkRepo,
		serverClient: serverClient,
		cfg:          cfg,
	}
}

func (w *CreateInstanceWorker) Work(ctx context.Context, riverJob *river.Job[job.CreateInstance]) (ret error) {
	span := trace.SpanFromContext(ctx)
	span.AddLink(trace.Link{
		SpanContext: riverJob.Args.SpanContext.OTel(),
	})

	defer func() {
		if ret == nil {
			return
		}

		w.logger.ErrorContext(
			ctx,
			"job failed",
			"instance_id", riverJob.Args.InstanceID,
			"err", ret,
		)

		// we only want to remove the instance once we exhausted all attempts.
		if riverJob.Attempt < riverJob.MaxAttempts {
			return
		}

		if err := w.insRepo.ApplyStatusReports(ctx, []resource.InstanceStatusReport{
			{
				InstanceID: riverJob.Args.InstanceID,
				State:      resource.InstanceStateDeleted,
			},
		}); err != nil {
			w.logger.ErrorContext(
				ctx,
				"failed to remove instance after exhausting all attempts",
				"instance_id", riverJob.Args.InstanceID,
				"err", err,
			)
		}
	}()

	if err := riverJob.Args.Validate(); err != nil {
		return fmt.Errorf("validate args: %w", err)
	}

	ins, err := w.insRepo.GetInstanceByID(ctx, riverJob.Args.InstanceID)
	if err != nil {
		return fmt.Errorf("ins by id: %w", err)
	}

	var serverID string
	if ins.ServerID != nil {
		serverID = *ins.ServerID
	} else {
		mcVersion, err := w.chunkRepo.GetMinecraftVersionByVersion(ctx, ins.FlavorVersion.MinecraftVersion)
		if err != nil {
			return fmt.Errorf("minecraft version: %w", err)
		}

		if ins.FlavorVersion.ImageID == "" {
			return fmt.Errorf("flavor version %s has no image id set", ins.FlavorVersion.ID)
		}

		// FIXME: list servers and try to find a server with label that contains the instance id.
		//        the way it is right now we still orphan servers if update instance fails.
		id, err := w.serverClient.CreateMinigameServer(ctx, ins.ID, mcVersion.ServerFlavorID, ins.FlavorVersion.ImageID, nil)
		if err != nil {
			return fmt.Errorf("create server: %w", err)
		}

		if err := w.insRepo.UpdateInstanceServerID(ctx, ins.ID, id); err != nil {
			return fmt.Errorf("update instance server id: %w", err)
		}

		serverID = id
	}

	ticker := time.NewTicker(w.cfg.StatusCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			status, err := w.serverClient.GetMinigameServer(ctx, serverID)
			if err != nil {
				if errors.Is(err, serverapi.ErrServerNotFound) {
					w.logger.InfoContext(
						ctx,
						"server not found, cancelling job",
						"server_id", serverID,
						"instance_id", riverJob.Args.InstanceID,
					)

					if err := w.insRepo.ApplyStatusReports(ctx, []resource.InstanceStatusReport{
						{
							InstanceID: riverJob.Args.InstanceID,
							State:      resource.InstanceStateDeleted,
						},
					}); err != nil {
						w.logger.ErrorContext(
							ctx,
							"failed to update instance state",
							"instance_id", riverJob.Args.InstanceID,
							"err", err,
						)
					}

					return river.JobCancel(fmt.Errorf("server %s not found", serverID))
				}

				w.logger.ErrorContext(ctx, "get server status failed", "server_id", serverID, "err", err)
				continue
			}

			switch status.State {
			case serverapi.StateRunning:
				var (
					address string
					port    uint16
				)
				if status.Network != nil {
					address = status.Network.Address
					port = status.Network.Port
				}

				if err := w.insRepo.UpdateInstance(ctx, riverJob.Args.InstanceID, address, port); err != nil {
					return fmt.Errorf("update instance: %w", err)
				}

				if err := w.insRepo.ApplyStatusReports(ctx, []resource.InstanceStatusReport{
					{
						InstanceID: riverJob.Args.InstanceID,
						State:      resource.InstanceStateRunning,
						Port:       port,
					},
				}); err != nil {
					return fmt.Errorf("apply status report: %w", err)
				}

				w.logger.InfoContext(
					ctx,
					"instance running",
					"instance_id", riverJob.Args.InstanceID,
					"server_id", serverID,
				)

				return nil
			case serverapi.StateError:
				w.logger.InfoContext(
					ctx,
					"server in error state, deleting server",
					"server_id", serverID,
					"instance_id", riverJob.Args.InstanceID,
				)
				if err := w.serverClient.DeleteMinigameServer(ctx, serverID); err != nil {
					w.logger.ErrorContext(ctx, "failed to delete errored server", "server_id", serverID, "err", err)
				}

				if err := w.insRepo.ApplyStatusReports(ctx, []resource.InstanceStatusReport{
					{
						InstanceID: riverJob.Args.InstanceID,
						State:      resource.InstanceStateDeleted,
					},
				}); err != nil {
					w.logger.ErrorContext(
						ctx,
						"failed to update instance state",
						"instance_id", riverJob.Args.InstanceID,
						"err", err,
					)
				}

				return river.JobCancel(fmt.Errorf("server %s entered error state", serverID))
			default:
				// server still transitioning (pending/creating/updating/deleting), keep polling
			}
		case <-ctx.Done():
			// ctx is already done at this point, so use a fresh one to
			// still be able to clean up the server via the server api.
			if err := w.serverClient.DeleteMinigameServer(context.Background(), serverID); err != nil {
				w.logger.ErrorContext(ctx, "failed to delete server after job timeout", "server_id", serverID, "err", err)
			}

			if err := w.insRepo.ApplyStatusReports(context.Background(), []resource.InstanceStatusReport{
				{
					InstanceID: riverJob.Args.InstanceID,
					State:      resource.InstanceStateDeleted,
				},
			}); err != nil {
				w.logger.ErrorContext(
					ctx,
					"failed to update instance state",
					"instance_id", riverJob.Args.InstanceID,
					"err", err,
				)
			}

			return ctx.Err()
		}
	}
}

func (w *CreateInstanceWorker) Timeout(*river.Job[job.CreateInstance]) time.Duration {
	return w.cfg.Timeout
}
