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

	"github.com/riverqueue/river"
	"github.com/spacechunks/explorer/controlplane/instance"
	"github.com/spacechunks/explorer/controlplane/job"
	"github.com/spacechunks/explorer/controlplane/serverapi"
	"github.com/spacechunks/explorer/internal/resource"
)

// CheckInstancesWorker periodically checks that every instance believed to
// be running still has a server on the server api. instances whose server
// no longer exists are removed, since there is nothing left to reconcile
// them against.
type CheckInstancesWorker struct {
	river.WorkerDefaults[job.CheckInstances]

	logger       *slog.Logger
	insRepo      instance.Repository
	serverClient serverapi.Client
}

func NewCheckInstancesWorker(
	logger *slog.Logger,
	insRepo instance.Repository,
	serverClient serverapi.Client,
) *CheckInstancesWorker {
	return &CheckInstancesWorker{
		logger:       logger,
		insRepo:      insRepo,
		serverClient: serverClient,
	}
}

func (w *CheckInstancesWorker) Work(ctx context.Context, _ *river.Job[job.CheckInstances]) error {
	refs, err := w.insRepo.ListRunningInstancesWithServerID(ctx)
	if err != nil {
		return fmt.Errorf("list running instances: %w", err)
	}

	toRemove := make([]resource.InstanceStatusReport, 0, len(refs))

	for _, ref := range refs {
		logger := w.logger.With("instance_id", ref.InstanceID, "server_id", ref.ServerID)

		if _, err := w.serverClient.GetMinigameServer(ctx, ref.ServerID); err != nil {
			if !errors.Is(err, serverapi.ErrServerNotFound) {
				logger.ErrorContext(ctx, "failed to get server", "err", err)
				continue
			}

			logger.InfoContext(
				ctx,
				"server no longer exists, removing instance",
				"server_id", ref.ServerID,
				"instance_id", ref.InstanceID,
			)

			toRemove = append(toRemove, resource.InstanceStatusReport{
				InstanceID: ref.InstanceID,
				State:      resource.InstanceStateDeleted,
			})
		}
	}

	if len(toRemove) == 0 {
		return nil
	}

	if err := w.insRepo.ApplyStatusReports(ctx, toRemove); err != nil {
		return fmt.Errorf("remove instances: %w", err)
	}

	return nil
}
