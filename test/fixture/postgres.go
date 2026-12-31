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

package fixture

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/amacneil/dbmate/v2/pkg/dbmate"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/moby/moby/api/types/container"
	"github.com/riverqueue/river"
	"github.com/spacechunks/explorer/controlplane"
	"github.com/spacechunks/explorer/controlplane/blob"
	cperrs "github.com/spacechunks/explorer/controlplane/errors"
	"github.com/spacechunks/explorer/controlplane/postgres"
	"github.com/spacechunks/explorer/controlplane/serverapi"
	"github.com/spacechunks/explorer/controlplane/worker"
	"github.com/spacechunks/explorer/internal/image"
	"github.com/spacechunks/explorer/internal/resource"
	"github.com/spacechunks/explorer/test"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

type Postgres struct {
	logger     *slog.Logger
	DB         *postgres.DB
	Pool       *pgxpool.Pool
	ConnString string
}

func NewPostgres() *Postgres {
	return &Postgres{
		logger: slog.New(slog.NewTextHandler(os.Stdout, nil)),
	}
}

func (p *Postgres) Run(t *testing.T, ctx context.Context) {
	var (
		user = os.Getenv("FUNCTESTS_POSTGRES_USER")
		pass = os.Getenv("FUNCTESTS_POSTGRES_PASS")
		db   = os.Getenv("FUNCTESTS_POSTGRES_DB")
	)

	testcontainers.ReadConfig()
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Name:         "functests-db-" + test.RandHexStr(t),
			Image:        os.Getenv("FUNCTESTS_POSTGRES_IMAGE"),
			ExposedPorts: []string{"5432/tcp"},
			Env: map[string]string{
				"POSTGRES_USER":     user,
				"POSTGRES_PASSWORD": pass,
				"POSTGRES_DB":       db,
			},
			HostConfigModifier: func(cfg *container.HostConfig) {
				cfg.AutoRemove = true
			},
			WaitingFor: wait.ForLog(".*database system is ready to accept connections.*").
				AsRegexp().
				WithPollInterval(1 * time.Second),
		},
		Started: true,
	})

	require.NoError(t, err)

	ip, err := ctr.Host(ctx)
	require.NoError(t, err)

	mapped, err := ctr.MappedPort(ctx, "5432")
	require.NoError(t, err)

	p.ConnString = fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable", user, pass, ip, mapped.Port(), db)

	u, err := url.Parse(p.ConnString)
	require.NoError(t, err)

	mate := dbmate.New(u)

	err = mate.Wait()
	require.NoError(t, err)

	mate.MigrationsDir = []string{"../../../controlplane/postgres/migrations"}
	require.NoError(t, mate.Migrate())

	pool, err := pgxpool.New(ctx, p.ConnString)
	require.NoError(t, err)

	p.Pool = pool
	p.DB = postgres.NewDB(p.logger, pool)
}

// CreateRiverClient creates a new river client calling [controlplane.CreateRiverClient]
// and assigning it to the [postgres.DB] instance wrapped by this struct. do not call this
// function if you are using postgres in combination with the control plane fixture as this
// would start a second, independent river client/worker pool next to the one already
// started and used by the control plane. use [Postgres.AttachRiverClient] instead in that
// case.
//
// also needs to be called AFTER [Postgres.Run].
func (p *Postgres) CreateRiverClient(t *testing.T, opts ...PostgresRiverClientOption) {
	ctx := context.Background()

	riverClient := p.newRiverClient(t, opts...)

	err := riverClient.Start(ctx)
	require.NoError(t, err)

	t.Cleanup(func() {
		riverClient.Stop(ctx)
	})
}

// AttachRiverClient creates a new river client, just like [Postgres.CreateRiverClient],
// and assigns it to the [postgres.DB] instance wrapped by this struct, but never starts
// it. this means no jobs will be worked by it. it exists solely to allow inserting jobs
// via [postgres.DB], e.g. when directly creating database records as part of test setup
// (bypassing the control planes API), without having the jobs actually be worked by a
// second river client/worker pool running next to the one already started by the control
// plane fixture.
//
// also needs to be called AFTER [Postgres.Run].
func (p *Postgres) AttachRiverClient(t *testing.T, opts ...PostgresRiverClientOption) {
	p.newRiverClient(t, opts...)
}

type PostgresRiverClientOption func(*postgresRiverClientOptions)

type postgresRiverClientOptions struct {
	ServerAPIEndpoint string
}

// WithRiverServerAPIEndpoint overrides the server api endpoint the river
// client's workers will use, e.g. the url of a [FakeServerAPI].
func WithRiverServerAPIEndpoint(endpoint string) PostgresRiverClientOption {
	return func(opts *postgresRiverClientOptions) {
		opts.ServerAPIEndpoint = endpoint
	}
}

func (p *Postgres) newRiverClient(t *testing.T, opts ...PostgresRiverClientOption) *river.Client[pgx.Tx] {
	if p.Pool == nil || p.DB == nil {
		t.Fatal("db connection is nil, call after Run")
	}

	options := postgresRiverClientOptions{
		ServerAPIEndpoint: "http://localhost:5001",
	}

	for _, opt := range opts {
		opt(&options)
	}

	var (
		ctx        = context.Background()
		imgService = image.NewService(p.logger, OCIRegsitryUser, OCIRegistryPass, t.TempDir())
		s3client   = NewS3Client(t, ctx)
	)

	riverClient, err := controlplane.CreateRiverClient(
		p.logger,
		p.DB,
		imgService,
		blob.NewS3Store(Bucket, s3client, s3.NewPresignClient(s3client)),
		p.Pool,
		p.DB,
		p.DB,
		1*time.Second,
		5*time.Second,
		1*time.Second,
		worker.CreateImageWorkerConfig{
			ImagePlatform:            runtime.GOOS + "/" + runtime.GOARCH,
			ImageStatusCheckInterval: 200 * time.Millisecond,
		},
		worker.CreateCheckpointWorkerConfig{
			Timeout:             5 * time.Second,
			StatusCheckInterval: 1 * time.Second,
		},
		worker.CreateResourcePackWorkerConfig{
			PackTemplateKey: "blabla",
		},
		worker.CreateInstanceWorkerConfig{
			Timeout:             5 * time.Second,
			StatusCheckInterval: 1 * time.Second,
		},
		serverapi.NewClient(options.ServerAPIEndpoint),
		p.DB,
		p.DB,
	)
	require.NoError(t, err)

	p.DB.SetRiverClient(riverClient)

	return riverClient
}

type CreateOptions struct {
	WithFlavors        bool
	WithFlavorVersions bool
	WithOwner          bool
}

var CreateOptionsAll = CreateOptions{
	WithFlavors:        true,
	WithFlavorVersions: true,
	WithOwner:          true,
}

// CreateChunk inserts a chunk and all flavors. it also updates
// the passed object so that dynamically generated values of fields
// like id or created_at have the correct value.
func (p *Postgres) CreateChunk(t *testing.T, c *resource.Chunk, opts CreateOptions) {
	ctx := context.Background()

	if opts.WithOwner {
		p.CreateUser(t, &c.Owner)
	}

	q := `
INSERT INTO chunks
	(id, name, description, tags, created_at, updated_at, owner_id, thumbnail_hash, thumbnail_updated_at, deleted_at)
VALUES
    ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
`
	_, err := p.Pool.Exec(
		ctx,
		q,
		c.ID,
		c.Name,
		c.Description,
		c.Tags,
		c.CreatedAt,
		c.UpdatedAt,
		c.Owner.ID,
		c.Thumbnail.Hash,
		time.Now(),
		c.DeletedAt,
	)
	require.NoError(t, err)

	if opts.WithFlavors {
		flavors := make([]resource.Flavor, 0, len(c.Flavors))
		for i := range c.Flavors {
			p.CreateFlavor(t, c.ID, &c.Flavors[i], opts)
			flavors = append(flavors, c.Flavors[i])
		}
		c.Flavors = flavors
	}
}

// CreateFlavor inserts a flavor. it also updates the passed object
// so that dynamically generated values of fields like id or created_at
// have the correct value.
func (p *Postgres) CreateFlavor(t *testing.T, chunkID string, f *resource.Flavor, opts CreateOptions) {
	var (
		ctx = context.Background()
		id  = test.NewUUIDv7(t)
	)

	f.ID = id

	q := `
INSERT INTO flavors
    (id, chunk_id, name, created_at, updated_at, deleted_at)
VALUES
    ($1, $2, $3, $4, $5, $6);
`

	_, err := p.Pool.Exec(ctx, q, id, chunkID, f.Name, f.CreatedAt, f.UpdatedAt, f.DeletedAt)
	require.NoError(t, err)

	if opts.WithFlavorVersions {
		// insert versions in reverse order to ensure that
		// the latest version actually has the most recent timestamp.
		// since the latest version is the first in the list, inserting
		// without reversing the slice would mean that the latest
		// version has the oldest timestamp and the oldest version has
		// the most recent timestamp.
		slices.Reverse(f.Versions)
		for i := range f.Versions {
			p.CreateFlavorVersion(t, f.ID, &f.Versions[i])
		}
		slices.Reverse(f.Versions) // reverse again to our desired ordering latest -> oldest
	}
}

// CreateInstance inserts an instance and the chunk as well as all flavors
// belonging to the chunk. it also updates the passed object so that dynamically
// generated values of fields like id or created_at have the correct value.
func (p *Postgres) CreateInstance(t *testing.T, nodeID string, ins *resource.Instance) {
	ctx := context.Background()

	p.CreateChunk(t, &ins.Chunk, CreateOptions{
		WithFlavors:        true,
		WithFlavorVersions: true,
		WithOwner:          true,
	})

	p.CreateUser(t, &ins.Owner)

	for _, f := range ins.Chunk.Flavors {
		for _, v := range f.Versions {
			// use hash to find flavor version here, because
			// id set in the passed instance will not match
			// due to CreateChunk generating new ids.
			if ins.FlavorVersion.Hash == v.Hash {
				ins.FlavorVersion = v
			}
		}
	}

	created, err := p.DB.CreateInstance(ctx, *ins)
	require.NoError(t, err)

	*ins = created
}

func (p *Postgres) CreateFlavorVersion(t *testing.T, flavorID string, version *resource.FlavorVersion) {
	ctx := context.Background()
	created, err := p.DB.CreateFlavorVersion(ctx, flavorID, *version, "")
	require.NoError(t, err)

	q := `UPDATE flavor_versions SET build_status = $1, image_id = $2 WHERE id = $3`
	_, err = p.Pool.Exec(ctx, q, version.BuildStatus, nullIfEmptyStr(version.ImageID), created.ID)
	require.NoError(t, err)

	created.BuildStatus = version.BuildStatus
	created.ImageID = version.ImageID

	*version = created
}

// nullIfEmptyStr returns nil for an empty string, so it can be used as a
// "no value" parameter for a nullable column.
func nullIfEmptyStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (p *Postgres) CreateUser(t *testing.T, u *resource.User) {
	ctx := context.Background()
	// in some tests we create multiple resource with the same user,
	// so we should not fail if the user is already present, and instead
	// return the already created user.
	present, err := p.DB.GetUserByIDPID(ctx, u.IDPID)
	if errors.Is(err, cperrs.ErrNotFound) {
		created, err := p.DB.CreateUser(ctx, *u)
		require.NoError(t, err)
		*u = created
		return
	}
	require.NoError(t, err)
	*u = present
}

func (p *Postgres) InsertNode(t *testing.T) {
	ctx := context.Background()
	q := `INSERT INTO nodes (id, name, address, checkpoint_api_endpoint, slots) VALUES ($1, $2, $3, $4, $5)`
	_, err := p.Pool.Exec(ctx, q, Node().ID, Node().Name, Node().Addr, Node().CheckpointAPIEndpoint, Node().Slots)
	require.NoError(t, err)
}

func (p *Postgres) InsertMinecraftVersion(t *testing.T) {
	ctx := context.Background()
	_, err := p.Pool.Exec(
		ctx,
		`INSERT INTO minecraft_versions (version, image_url, server_flavor_id) VALUES ($1, $2, $3)`,
		MinecraftVersion,
		"http://example.com/minecraft",
		ServerFlavorID,
	)
	require.NoError(t, err)
}
