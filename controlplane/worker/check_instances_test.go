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

package worker_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"testing"

	"github.com/riverqueue/river"
	"github.com/spacechunks/explorer/controlplane/job"
	"github.com/spacechunks/explorer/controlplane/serverapi"
	"github.com/spacechunks/explorer/controlplane/worker"
	"github.com/spacechunks/explorer/internal/mock"
	"github.com/spacechunks/explorer/internal/resource"
	mocky "github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// if the server still exists, the instance must be left untouched.
func TestCheckInstancesWorkerServerStillExists(t *testing.T) {
	var (
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		ref              = resource.InstanceServerRef{
			InstanceID: "instance-id",
			ServerID:   "server-id",
		}
	)

	mockInsRepo.EXPECT().
		ListRunningInstancesWithServerID(mocky.Anything).
		Return([]resource.InstanceServerRef{ref}, nil)

	mockServerClient.EXPECT().
		GetMinigameServer(mocky.Anything, ref.ServerID).
		Return(serverapi.MinigameServer{State: serverapi.StateRunning}, nil)

	w := worker.NewCheckInstancesWorker(logger, mockInsRepo, mockServerClient)

	err := w.Work(context.Background(), &river.Job[job.CheckInstances]{})
	require.NoError(t, err)
}

// if the server no longer exists, the instance must be removed.
func TestCheckInstancesWorkerServerNotFoundRemovesInstance(t *testing.T) {
	var (
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		ref              = resource.InstanceServerRef{
			InstanceID: "instance-id",
			ServerID:   "server-id",
		}
	)

	mockInsRepo.EXPECT().
		ListRunningInstancesWithServerID(mocky.Anything).
		Return([]resource.InstanceServerRef{ref}, nil)

	mockServerClient.EXPECT().
		GetMinigameServer(mocky.Anything, ref.ServerID).
		Return(serverapi.MinigameServer{}, serverapi.ErrServerNotFound)

	mockInsRepo.EXPECT().
		ApplyStatusReports(mocky.Anything, []resource.InstanceStatusReport{
			{
				InstanceID: ref.InstanceID,
				State:      resource.InstanceStateDeleted,
			},
		}).
		Return(nil)

	w := worker.NewCheckInstancesWorker(logger, mockInsRepo, mockServerClient)

	err := w.Work(context.Background(), &river.Job[job.CheckInstances]{})
	require.NoError(t, err)
}

// multiple instances whose server no longer exists must be removed via a
// single batched ApplyStatusReports call, not one call per instance.
func TestCheckInstancesWorkerBatchesRemovals(t *testing.T) {
	var (
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		refs             = []resource.InstanceServerRef{
			{InstanceID: "instance-1", ServerID: "server-1"},
			{InstanceID: "instance-2", ServerID: "server-2"},
		}
	)

	mockInsRepo.EXPECT().
		ListRunningInstancesWithServerID(mocky.Anything).
		Return(refs, nil)

	mockServerClient.EXPECT().
		GetMinigameServer(mocky.Anything, "server-1").
		Return(serverapi.MinigameServer{}, serverapi.ErrServerNotFound)

	mockServerClient.EXPECT().
		GetMinigameServer(mocky.Anything, "server-2").
		Return(serverapi.MinigameServer{}, serverapi.ErrServerNotFound)

	mockInsRepo.EXPECT().
		ApplyStatusReports(mocky.Anything, []resource.InstanceStatusReport{
			{
				InstanceID: "instance-1",
				State:      resource.InstanceStateDeleted,
			},
			{
				InstanceID: "instance-2",
				State:      resource.InstanceStateDeleted,
			},
		}).
		Return(nil).
		Once()

	w := worker.NewCheckInstancesWorker(logger, mockInsRepo, mockServerClient)

	err := w.Work(context.Background(), &river.Job[job.CheckInstances]{})
	require.NoError(t, err)
}

// a transient error from the server api must not remove the instance and
// must not abort checking the remaining instances.
func TestCheckInstancesWorkerGetServerTransientErrorKeepsGoing(t *testing.T) {
	var (
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		refs             = []resource.InstanceServerRef{
			{InstanceID: "instance-1", ServerID: "server-1"},
			{InstanceID: "instance-2", ServerID: "server-2"},
		}
	)

	mockInsRepo.EXPECT().
		ListRunningInstancesWithServerID(mocky.Anything).
		Return(refs, nil)

	mockServerClient.EXPECT().
		GetMinigameServer(mocky.Anything, "server-1").
		Return(serverapi.MinigameServer{}, errors.New("transient error"))

	mockServerClient.EXPECT().
		GetMinigameServer(mocky.Anything, "server-2").
		Return(serverapi.MinigameServer{}, serverapi.ErrServerNotFound)

	mockInsRepo.EXPECT().
		ApplyStatusReports(mocky.Anything, []resource.InstanceStatusReport{
			{
				InstanceID: "instance-2",
				State:      resource.InstanceStateDeleted,
			},
		}).
		Return(nil)

	w := worker.NewCheckInstancesWorker(logger, mockInsRepo, mockServerClient)

	err := w.Work(context.Background(), &river.Job[job.CheckInstances]{})
	require.NoError(t, err)
}

// a failure to apply the batched removal must fail the job, so river
// retries it instead of silently dropping the removals.
func TestCheckInstancesWorkerApplyStatusReportsFailurePropagates(t *testing.T) {
	var (
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		ref              = resource.InstanceServerRef{
			InstanceID: "instance-id",
			ServerID:   "server-id",
		}
		wantErr = errors.New("remove failed")
	)

	mockInsRepo.EXPECT().
		ListRunningInstancesWithServerID(mocky.Anything).
		Return([]resource.InstanceServerRef{ref}, nil)

	mockServerClient.EXPECT().
		GetMinigameServer(mocky.Anything, ref.ServerID).
		Return(serverapi.MinigameServer{}, serverapi.ErrServerNotFound)

	mockInsRepo.EXPECT().
		ApplyStatusReports(mocky.Anything, []resource.InstanceStatusReport{
			{
				InstanceID: ref.InstanceID,
				State:      resource.InstanceStateDeleted,
			},
		}).
		Return(wantErr)

	w := worker.NewCheckInstancesWorker(logger, mockInsRepo, mockServerClient)

	err := w.Work(context.Background(), &river.Job[job.CheckInstances]{})
	require.ErrorIs(t, err, wantErr)
}

func TestCheckInstancesWorkerListFails(t *testing.T) {
	var (
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		wantErr          = errors.New("list failed")
	)

	mockInsRepo.EXPECT().
		ListRunningInstancesWithServerID(mocky.Anything).
		Return(nil, wantErr)

	w := worker.NewCheckInstancesWorker(logger, mockInsRepo, mockServerClient)

	err := w.Work(context.Background(), &river.Job[job.CheckInstances]{})
	require.ErrorIs(t, err, wantErr)
}
