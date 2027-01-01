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
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/spacechunks/explorer/controlplane/job"
	"github.com/spacechunks/explorer/controlplane/serverapi"
	"github.com/spacechunks/explorer/controlplane/worker"
	"github.com/spacechunks/explorer/internal/mock"
	"github.com/spacechunks/explorer/internal/resource"
	"github.com/spacechunks/explorer/test/fixture"
	mocky "github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const flavorID = "flavor-id"

func TestCreateInstanceWorker(t *testing.T) {
	var (
		ctx, cancel      = context.WithTimeout(context.Background(), 10*time.Second)
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		mockChunkRepo    = mock.NewMockChunkRepository(t)
		ins              = fixture.Instance()
		serverID         = "server-id"
		port             = uint16(25565)
	)
	defer cancel()

	mockInsRepo.EXPECT().
		GetInstanceByID(mocky.Anything, ins.ID).
		Return(ins, nil)

	mockChunkRepo.EXPECT().
		GetMinecraftVersionByVersion(mocky.Anything, ins.FlavorVersion.MinecraftVersion).
		Return(resource.MinecraftVersion{ServerFlavorID: flavorID}, nil)

	mockServerClient.EXPECT().
		CreateMinigameServer(mocky.Anything, ins.ID, flavorID, ins.FlavorVersion.ImageID, mocky.Anything).
		Return(serverID, nil)

	mockInsRepo.EXPECT().
		UpdateInstanceServerID(mocky.Anything, ins.ID, serverID).
		Return(nil)

	mockServerClient.EXPECT().
		GetMinigameServer(mocky.Anything, serverID).
		Return(serverapi.MinigameServer{
			State: serverapi.StateRunning,
			Network: &serverapi.Network{
				Address: "10.0.0.1",
				Port:    port,
			},
		}, nil)

	mockInsRepo.EXPECT().
		UpdateInstance(mocky.Anything, ins.ID, "10.0.0.1", port).
		Return(nil)

	mockInsRepo.EXPECT().
		ApplyStatusReports(mocky.Anything, []resource.InstanceStatusReport{
			{
				InstanceID: ins.ID,
				State:      resource.InstanceStateRunning,
				Port:       port,
			},
		}).
		Return(nil)

	w := worker.NewCreateInstanceWorker(
		logger,
		mockInsRepo,
		mockChunkRepo,
		mockServerClient,
		worker.CreateInstanceWorkerConfig{
			Timeout:             10 * time.Second,
			StatusCheckInterval: 5 * time.Millisecond,
		},
	)

	riverJob := &river.Job[job.CreateInstance]{
		JobRow: &rivertype.JobRow{},
		Args: job.CreateInstance{
			InstanceID: ins.ID,
		},
	}

	err := w.Work(ctx, riverJob)
	require.NoError(t, err)
}

// if the job's context is done (e.g. because the job timed out) before the
// server reaches a terminal state, the worker must clean up both the server
// (via the server api) and, once attempts are exhausted, the instance row
// itself (via ApplyStatusReports with [resource.InstanceStateDeleted]).
func TestCreateInstanceWorkerJobTimeoutExceeded(t *testing.T) {
	var (
		ctx, cancel      = context.WithTimeout(context.Background(), 30*time.Millisecond)
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		mockChunkRepo    = mock.NewMockChunkRepository(t)
		ins              = fixture.Instance()
		serverID         = "server-id"
	)
	defer cancel()

	mockInsRepo.EXPECT().
		GetInstanceByID(mocky.Anything, ins.ID).
		Return(ins, nil)

	mockChunkRepo.EXPECT().
		GetMinecraftVersionByVersion(mocky.Anything, ins.FlavorVersion.MinecraftVersion).
		Return(resource.MinecraftVersion{ServerFlavorID: flavorID}, nil)

	mockServerClient.EXPECT().
		CreateMinigameServer(mocky.Anything, ins.ID, flavorID, ins.FlavorVersion.ImageID, mocky.Anything).
		Return(serverID, nil)

	mockInsRepo.EXPECT().
		UpdateInstanceServerID(mocky.Anything, ins.ID, serverID).
		Return(nil)

	// the server never reaches a terminal state before the job's context
	// is done, so the worker has to fall back to the ctx.Done() branch.
	mockServerClient.EXPECT().
		GetMinigameServer(mocky.Anything, serverID).
		Return(serverapi.MinigameServer{
			State: serverapi.StateCreating,
		}, nil)

	mockServerClient.EXPECT().
		DeleteMinigameServer(mocky.Anything, serverID).
		Return(nil)

	// the job exhausts its only attempt, so the worker is expected to
	// remove the instance as well.
	mockInsRepo.EXPECT().
		ApplyStatusReports(mocky.Anything, []resource.InstanceStatusReport{
			{
				InstanceID: ins.ID,
				State:      resource.InstanceStateDeleted,
			},
		}).
		Return(nil)

	w := worker.NewCreateInstanceWorker(
		logger,
		mockInsRepo,
		mockChunkRepo,
		mockServerClient,
		worker.CreateInstanceWorkerConfig{
			Timeout:             30 * time.Millisecond,
			StatusCheckInterval: 5 * time.Millisecond,
		},
	)

	riverJob := &river.Job[job.CreateInstance]{
		JobRow: &rivertype.JobRow{
			Attempt:     1,
			MaxAttempts: 1,
		},
		Args: job.CreateInstance{
			InstanceID: ins.ID,
		},
	}

	err := w.Work(ctx, riverJob)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	// explicitly assert (on top of the EXPECT() setup above, which already
	// fails the test if the call never happens) that ApplyStatusReports was
	// called to remove the instance once the job timed out.
	mockInsRepo.AssertCalled(t, "ApplyStatusReports", mocky.Anything, []resource.InstanceStatusReport{
		{
			InstanceID: ins.ID,
			State:      resource.InstanceStateDeleted,
		},
	})
}

// if the job's context is done (e.g. because the job timed out) before the
// server reaches a terminal state, the worker must still clean up the
// server via the server api, even if that cleanup call itself fails.
func TestCreateInstanceWorkerTimeoutDeletesServerEvenIfDeleteFails(t *testing.T) {
	var (
		ctx, cancel      = context.WithTimeout(context.Background(), 30*time.Millisecond)
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		mockChunkRepo    = mock.NewMockChunkRepository(t)
		ins              = fixture.Instance()
		serverID         = "server-id"
	)
	defer cancel()

	mockInsRepo.EXPECT().
		GetInstanceByID(mocky.Anything, ins.ID).
		Return(ins, nil)

	mockChunkRepo.EXPECT().
		GetMinecraftVersionByVersion(mocky.Anything, ins.FlavorVersion.MinecraftVersion).
		Return(resource.MinecraftVersion{ServerFlavorID: flavorID}, nil)

	mockServerClient.EXPECT().
		CreateMinigameServer(mocky.Anything, ins.ID, flavorID, ins.FlavorVersion.ImageID, mocky.Anything).
		Return(serverID, nil)

	mockInsRepo.EXPECT().
		UpdateInstanceServerID(mocky.Anything, ins.ID, serverID).
		Return(nil)

	mockServerClient.EXPECT().
		GetMinigameServer(mocky.Anything, serverID).
		Return(serverapi.MinigameServer{
			State: serverapi.StateCreating,
		}, nil)

	mockServerClient.EXPECT().
		DeleteMinigameServer(mocky.Anything, serverID).
		Return(errors.New("delete failed"))

	mockInsRepo.EXPECT().
		ApplyStatusReports(mocky.Anything, []resource.InstanceStatusReport{
			{
				InstanceID: ins.ID,
				State:      resource.InstanceStateDeleted,
			},
		}).
		Return(nil)

	w := worker.NewCreateInstanceWorker(
		logger,
		mockInsRepo,
		mockChunkRepo,
		mockServerClient,
		worker.CreateInstanceWorkerConfig{
			Timeout:             30 * time.Millisecond,
			StatusCheckInterval: 5 * time.Millisecond,
		},
	)

	riverJob := &river.Job[job.CreateInstance]{
		JobRow: &rivertype.JobRow{
			Attempt:     1,
			MaxAttempts: 1,
		},
		Args: job.CreateInstance{
			InstanceID: ins.ID,
		},
	}

	err := w.Work(ctx, riverJob)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	mockInsRepo.AssertCalled(t, "ApplyStatusReports", mocky.Anything, []resource.InstanceStatusReport{
		{
			InstanceID: ins.ID,
			State:      resource.InstanceStateDeleted,
		},
	})
}

func TestCreateInstanceWorkerServerError(t *testing.T) {
	var (
		ctx              = context.Background()
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		mockChunkRepo    = mock.NewMockChunkRepository(t)
		ins              = fixture.Instance()
		serverID         = "server-id"
	)

	mockInsRepo.EXPECT().
		GetInstanceByID(mocky.Anything, ins.ID).
		Return(ins, nil)

	mockChunkRepo.EXPECT().
		GetMinecraftVersionByVersion(mocky.Anything, ins.FlavorVersion.MinecraftVersion).
		Return(resource.MinecraftVersion{ServerFlavorID: flavorID}, nil)

	mockServerClient.EXPECT().
		CreateMinigameServer(mocky.Anything, ins.ID, flavorID, ins.FlavorVersion.ImageID, mocky.Anything).
		Return(serverID, nil)

	mockInsRepo.EXPECT().
		UpdateInstanceServerID(mocky.Anything, ins.ID, serverID).
		Return(nil)

	mockServerClient.EXPECT().
		GetMinigameServer(mocky.Anything, serverID).
		Return(serverapi.MinigameServer{
			State: serverapi.StateError,
		}, nil)

	mockServerClient.EXPECT().
		DeleteMinigameServer(mocky.Anything, serverID).
		Return(nil)

	mockInsRepo.EXPECT().
		ApplyStatusReports(mocky.Anything, []resource.InstanceStatusReport{
			{
				InstanceID: ins.ID,
				State:      resource.InstanceStateDeleted,
			},
		}).
		Return(nil)

	w := worker.NewCreateInstanceWorker(
		logger,
		mockInsRepo,
		mockChunkRepo,
		mockServerClient,
		worker.CreateInstanceWorkerConfig{
			Timeout:             10 * time.Second,
			StatusCheckInterval: 5 * time.Millisecond,
		},
	)

	riverJob := &river.Job[job.CreateInstance]{
		JobRow: &rivertype.JobRow{
			Attempt:     1,
			MaxAttempts: 5,
		},
		Args: job.CreateInstance{
			InstanceID: ins.ID,
		},
	}

	err := w.Work(ctx, riverJob)

	var cancelErr *river.JobCancelError
	require.ErrorAs(t, err, &cancelErr)
	require.ErrorContains(t, err, serverID)
}

// if GetMinigameServer reports that the server does not exist (anymore), there is
// nothing left to wait for, so the job must be canceled instead of being
// retried, and the instance must be removed.
func TestCreateInstanceWorkerServerNotFound(t *testing.T) {
	var (
		ctx              = context.Background()
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		mockChunkRepo    = mock.NewMockChunkRepository(t)
		ins              = fixture.Instance()
		serverID         = "server-id"
	)

	mockInsRepo.EXPECT().
		GetInstanceByID(mocky.Anything, ins.ID).
		Return(ins, nil)

	mockChunkRepo.EXPECT().
		GetMinecraftVersionByVersion(mocky.Anything, ins.FlavorVersion.MinecraftVersion).
		Return(resource.MinecraftVersion{ServerFlavorID: flavorID}, nil)

	mockServerClient.EXPECT().
		CreateMinigameServer(mocky.Anything, ins.ID, flavorID, ins.FlavorVersion.ImageID, mocky.Anything).
		Return(serverID, nil)

	mockInsRepo.EXPECT().
		UpdateInstanceServerID(mocky.Anything, ins.ID, serverID).
		Return(nil)

	mockServerClient.EXPECT().
		GetMinigameServer(mocky.Anything, serverID).
		Return(serverapi.MinigameServer{}, serverapi.ErrServerNotFound)

	mockInsRepo.EXPECT().
		ApplyStatusReports(mocky.Anything, []resource.InstanceStatusReport{
			{
				InstanceID: ins.ID,
				State:      resource.InstanceStateDeleted,
			},
		}).
		Return(nil)

	w := worker.NewCreateInstanceWorker(
		logger,
		mockInsRepo,
		mockChunkRepo,
		mockServerClient,
		worker.CreateInstanceWorkerConfig{
			Timeout:             10 * time.Second,
			StatusCheckInterval: 5 * time.Millisecond,
		},
	)

	riverJob := &river.Job[job.CreateInstance]{
		JobRow: &rivertype.JobRow{
			Attempt:     1,
			MaxAttempts: 5,
		},
		Args: job.CreateInstance{
			InstanceID: ins.ID,
		},
	}

	err := w.Work(ctx, riverJob)

	var cancelErr *river.JobCancelError
	require.ErrorAs(t, err, &cancelErr)
	require.ErrorContains(t, err, serverID)
}

func TestCreateInstanceWorkerDeleteServerFailsStillCancelsJob(t *testing.T) {
	var (
		ctx              = context.Background()
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		mockChunkRepo    = mock.NewMockChunkRepository(t)
		ins              = fixture.Instance()
		serverID         = "server-id"
	)

	mockInsRepo.EXPECT().
		GetInstanceByID(mocky.Anything, ins.ID).
		Return(ins, nil)

	mockChunkRepo.EXPECT().
		GetMinecraftVersionByVersion(mocky.Anything, ins.FlavorVersion.MinecraftVersion).
		Return(resource.MinecraftVersion{ServerFlavorID: flavorID}, nil)

	mockServerClient.EXPECT().
		CreateMinigameServer(mocky.Anything, ins.ID, flavorID, ins.FlavorVersion.ImageID, mocky.Anything).
		Return(serverID, nil)

	mockInsRepo.EXPECT().
		UpdateInstanceServerID(mocky.Anything, ins.ID, serverID).
		Return(nil)

	mockServerClient.EXPECT().
		GetMinigameServer(mocky.Anything, serverID).
		Return(serverapi.MinigameServer{
			State: serverapi.StateError,
		}, nil)

	mockServerClient.EXPECT().
		DeleteMinigameServer(mocky.Anything, serverID).
		Return(errors.New("delete failed"))

	mockInsRepo.EXPECT().
		ApplyStatusReports(mocky.Anything, []resource.InstanceStatusReport{
			{
				InstanceID: ins.ID,
				State:      resource.InstanceStateDeleted,
			},
		}).
		Return(nil)

	w := worker.NewCreateInstanceWorker(
		logger,
		mockInsRepo,
		mockChunkRepo,
		mockServerClient,
		worker.CreateInstanceWorkerConfig{
			Timeout:             10 * time.Second,
			StatusCheckInterval: 5 * time.Millisecond,
		},
	)

	riverJob := &river.Job[job.CreateInstance]{
		JobRow: &rivertype.JobRow{
			Attempt:     1,
			MaxAttempts: 5,
		},
		Args: job.CreateInstance{
			InstanceID: ins.ID,
		},
	}

	err := w.Work(ctx, riverJob)

	var cancelErr *river.JobCancelError
	require.ErrorAs(t, err, &cancelErr)
}

func TestCreateInstanceWorkerRemovesInstanceWhenAttemptsExhausted(t *testing.T) {
	var (
		ctx              = context.Background()
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		mockChunkRepo    = mock.NewMockChunkRepository(t)
		ins              = fixture.Instance()
		wantErr          = errors.New("create server failed")
	)

	mockInsRepo.EXPECT().
		GetInstanceByID(mocky.Anything, ins.ID).
		Return(ins, nil)

	mockChunkRepo.EXPECT().
		GetMinecraftVersionByVersion(mocky.Anything, ins.FlavorVersion.MinecraftVersion).
		Return(resource.MinecraftVersion{ServerFlavorID: flavorID}, nil)

	mockServerClient.EXPECT().
		CreateMinigameServer(mocky.Anything, ins.ID, flavorID, ins.FlavorVersion.ImageID, mocky.Anything).
		Return("", wantErr)

	mockInsRepo.EXPECT().
		ApplyStatusReports(mocky.Anything, []resource.InstanceStatusReport{
			{
				InstanceID: ins.ID,
				State:      resource.InstanceStateDeleted,
			},
		}).
		Return(nil)

	w := worker.NewCreateInstanceWorker(
		logger,
		mockInsRepo,
		mockChunkRepo,
		mockServerClient,
		worker.CreateInstanceWorkerConfig{
			Timeout:             10 * time.Second,
			StatusCheckInterval: 5 * time.Millisecond,
		},
	)

	riverJob := &river.Job[job.CreateInstance]{
		JobRow: &rivertype.JobRow{
			Attempt:     5,
			MaxAttempts: 5,
		},
		Args: job.CreateInstance{
			InstanceID: ins.ID,
		},
	}

	err := w.Work(ctx, riverJob)
	require.ErrorIs(t, err, wantErr)
}

func TestCreateInstanceWorkerCreateServerFails(t *testing.T) {
	var (
		ctx              = context.Background()
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		mockChunkRepo    = mock.NewMockChunkRepository(t)
		ins              = fixture.Instance()
		wantErr          = errors.New("create server failed")
	)

	mockInsRepo.EXPECT().
		GetInstanceByID(mocky.Anything, ins.ID).
		Return(ins, nil)

	mockChunkRepo.EXPECT().
		GetMinecraftVersionByVersion(mocky.Anything, ins.FlavorVersion.MinecraftVersion).
		Return(resource.MinecraftVersion{ServerFlavorID: flavorID}, nil)

	mockServerClient.EXPECT().
		CreateMinigameServer(mocky.Anything, ins.ID, flavorID, ins.FlavorVersion.ImageID, mocky.Anything).
		Return("", wantErr)

	w := worker.NewCreateInstanceWorker(
		logger,
		mockInsRepo,
		mockChunkRepo,
		mockServerClient,
		worker.CreateInstanceWorkerConfig{
			Timeout:             10 * time.Second,
			StatusCheckInterval: 5 * time.Millisecond,
		},
	)

	riverJob := &river.Job[job.CreateInstance]{
		JobRow: &rivertype.JobRow{
			Attempt:     1,
			MaxAttempts: 5,
		},
		Args: job.CreateInstance{
			InstanceID: ins.ID,
		},
	}

	err := w.Work(ctx, riverJob)
	require.ErrorIs(t, err, wantErr)
}

func TestCreateInstanceWorkerUpdateInstanceFails(t *testing.T) {
	var (
		ctx              = context.Background()
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		mockChunkRepo    = mock.NewMockChunkRepository(t)
		ins              = fixture.Instance()
		serverID         = "server-id"
		port             = uint16(25565)
		wantErr          = errors.New("update instance failed")
	)

	mockInsRepo.EXPECT().
		GetInstanceByID(mocky.Anything, ins.ID).
		Return(ins, nil)

	mockChunkRepo.EXPECT().
		GetMinecraftVersionByVersion(mocky.Anything, ins.FlavorVersion.MinecraftVersion).
		Return(resource.MinecraftVersion{ServerFlavorID: flavorID}, nil)

	mockServerClient.EXPECT().
		CreateMinigameServer(mocky.Anything, ins.ID, flavorID, ins.FlavorVersion.ImageID, mocky.Anything).
		Return(serverID, nil)

	mockInsRepo.EXPECT().
		UpdateInstanceServerID(mocky.Anything, ins.ID, serverID).
		Return(nil)

	mockServerClient.EXPECT().
		GetMinigameServer(mocky.Anything, serverID).
		Return(serverapi.MinigameServer{
			State: serverapi.StateRunning,
			Network: &serverapi.Network{
				Address: "10.0.0.1",
				Port:    port,
			},
		}, nil)

	mockInsRepo.EXPECT().
		UpdateInstance(mocky.Anything, ins.ID, "10.0.0.1", port).
		Return(wantErr)

	w := worker.NewCreateInstanceWorker(
		logger,
		mockInsRepo,
		mockChunkRepo,
		mockServerClient,
		worker.CreateInstanceWorkerConfig{
			Timeout:             10 * time.Second,
			StatusCheckInterval: 5 * time.Millisecond,
		},
	)

	riverJob := &river.Job[job.CreateInstance]{
		JobRow: &rivertype.JobRow{
			Attempt:     1,
			MaxAttempts: 5,
		},
		Args: job.CreateInstance{
			InstanceID: ins.ID,
		},
	}

	err := w.Work(ctx, riverJob)
	require.ErrorIs(t, err, wantErr)
}

func TestCreateInstanceWorkerUpdateInstanceServerIDFails(t *testing.T) {
	var (
		ctx              = context.Background()
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		mockChunkRepo    = mock.NewMockChunkRepository(t)
		ins              = fixture.Instance()
		serverID         = "server-id"
		wantErr          = errors.New("update instance server id failed")
	)

	mockInsRepo.EXPECT().
		GetInstanceByID(mocky.Anything, ins.ID).
		Return(ins, nil)

	mockChunkRepo.EXPECT().
		GetMinecraftVersionByVersion(mocky.Anything, ins.FlavorVersion.MinecraftVersion).
		Return(resource.MinecraftVersion{ServerFlavorID: flavorID}, nil)

	mockServerClient.EXPECT().
		CreateMinigameServer(mocky.Anything, ins.ID, flavorID, ins.FlavorVersion.ImageID, mocky.Anything).
		Return(serverID, nil)

	mockInsRepo.EXPECT().
		UpdateInstanceServerID(mocky.Anything, ins.ID, serverID).
		Return(wantErr)

	w := worker.NewCreateInstanceWorker(
		logger,
		mockInsRepo,
		mockChunkRepo,
		mockServerClient,
		worker.CreateInstanceWorkerConfig{
			Timeout:             10 * time.Second,
			StatusCheckInterval: 5 * time.Millisecond,
		},
	)

	riverJob := &river.Job[job.CreateInstance]{
		JobRow: &rivertype.JobRow{
			Attempt:     1,
			MaxAttempts: 5,
		},
		Args: job.CreateInstance{
			InstanceID: ins.ID,
		},
	}

	err := w.Work(ctx, riverJob)
	require.ErrorIs(t, err, wantErr)
}

// if the server has already been created in a previous attempt of this
// job (server id persisted on the instance), the worker must not create
// it again and instead just wait for it to become ready.
func TestCreateInstanceWorkerServerAlreadyExists(t *testing.T) {
	var (
		ctx              = context.Background()
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		mockChunkRepo    = mock.NewMockChunkRepository(t)
		serverID         = "server-id"
		port             = uint16(25565)
		ins              = fixture.Instance(func(i *resource.Instance) {
			i.ServerID = &serverID
		})
	)

	mockInsRepo.EXPECT().
		GetInstanceByID(mocky.Anything, ins.ID).
		Return(ins, nil)

	mockServerClient.EXPECT().
		GetMinigameServer(mocky.Anything, serverID).
		Return(serverapi.MinigameServer{
			State: serverapi.StateRunning,
			Network: &serverapi.Network{
				Address: "10.0.0.1",
				Port:    port,
			},
		}, nil)

	mockInsRepo.EXPECT().
		UpdateInstance(mocky.Anything, ins.ID, "10.0.0.1", port).
		Return(nil)

	mockInsRepo.EXPECT().
		ApplyStatusReports(mocky.Anything, []resource.InstanceStatusReport{
			{
				InstanceID: ins.ID,
				State:      resource.InstanceStateRunning,
				Port:       port,
			},
		}).
		Return(nil)

	w := worker.NewCreateInstanceWorker(
		logger,
		mockInsRepo,
		mockChunkRepo,
		mockServerClient,
		worker.CreateInstanceWorkerConfig{
			Timeout:             10 * time.Second,
			StatusCheckInterval: 5 * time.Millisecond,
		},
	)

	riverJob := &river.Job[job.CreateInstance]{
		JobRow: &rivertype.JobRow{
			Attempt:     2,
			MaxAttempts: 5,
		},
		Args: job.CreateInstance{
			InstanceID: ins.ID,
		},
	}

	err := w.Work(ctx, riverJob)
	require.NoError(t, err)
}

func TestCreateInstanceWorkerInstanceNotFound(t *testing.T) {
	var (
		ctx              = context.Background()
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		mockChunkRepo    = mock.NewMockChunkRepository(t)
		ins              = fixture.Instance()
		wantErr          = errors.New("instance not found")
	)

	mockInsRepo.EXPECT().
		GetInstanceByID(mocky.Anything, ins.ID).
		Return(resource.Instance{}, wantErr)

	w := worker.NewCreateInstanceWorker(
		logger,
		mockInsRepo,
		mockChunkRepo,
		mockServerClient,
		worker.CreateInstanceWorkerConfig{
			Timeout:             10 * time.Second,
			StatusCheckInterval: 5 * time.Millisecond,
		},
	)

	riverJob := &river.Job[job.CreateInstance]{
		JobRow: &rivertype.JobRow{
			Attempt:     1,
			MaxAttempts: 5,
		},
		Args: job.CreateInstance{
			InstanceID: ins.ID,
		},
	}

	err := w.Work(ctx, riverJob)
	require.ErrorIs(t, err, wantErr)
}

func TestCreateInstanceWorkerInvalidArgs(t *testing.T) {
	var (
		ctx              = context.Background()
		logger           = slog.New(slog.NewTextHandler(os.Stdout, nil))
		mockInsRepo      = mock.NewMockInstanceRepository(t)
		mockServerClient = mock.NewMockServerapiClient(t)
		mockChunkRepo    = mock.NewMockChunkRepository(t)
	)

	w := worker.NewCreateInstanceWorker(
		logger,
		mockInsRepo,
		mockChunkRepo,
		mockServerClient,
		worker.CreateInstanceWorkerConfig{
			Timeout:             10 * time.Second,
			StatusCheckInterval: 5 * time.Millisecond,
		},
	)

	riverJob := &river.Job[job.CreateInstance]{
		JobRow: &rivertype.JobRow{
			Attempt:     1,
			MaxAttempts: 5,
		},
		Args: job.CreateInstance{
			InstanceID: "not-a-uuid",
		},
	}

	err := w.Work(ctx, riverJob)
	require.ErrorIs(t, err, job.ErrInvalidInstanceID)
}
