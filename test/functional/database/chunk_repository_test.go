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

package database

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertest"
	"github.com/spacechunks/explorer/controlplane/job"
	"github.com/spacechunks/explorer/internal/resource"
	"github.com/spacechunks/explorer/test"
	"github.com/spacechunks/explorer/test/fixture"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// FIXME: at some point we need to make sure in the tests
//        that we actually pick the right flavors that belong
//        to a chunk. same goes for flavor and flavor versions
//        currently, we omit checking ids, because they are
//        dynamically generated and it's a bit of a pain to test.

func TestCreateChunk(t *testing.T) {
	var (
		ctx = context.Background()
		pg  = fixture.NewPostgres()
	)

	pg.Run(t, ctx)

	u := fixture.User()

	pg.CreateUser(t, &u)

	expected := fixture.Chunk(func(tmp *resource.Chunk) {
		tmp.Owner = u
	})

	c, err := pg.DB.CreateChunk(ctx, expected)
	require.NoError(t, err)

	// ignore id, since it is dynamically generated
	assert.Equal(t, expected.Name, c.Name)
	assert.Equal(t, expected.Description, c.Description)
	assert.Equal(t, expected.Tags, c.Tags)
	assert.NotEmpty(t, c.CreatedAt)
	assert.NotEmpty(t, c.UpdatedAt)
	assert.Equal(t, "", c.Thumbnail.Hash)
}

func TestGetChunkByID(t *testing.T) {
	var (
		ctx = context.Background()
		pg  = fixture.NewPostgres()
	)

	pg.Run(t, ctx)
	pg.InsertMinecraftVersion(t)

	expected := fixture.Chunk(func(tmp *resource.Chunk) {
		tmp.DeletedAt = new(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	})

	pg.CreateChunk(t, &expected, fixture.CreateOptionsAll)

	actual, err := pg.DB.GetChunkByID(ctx, expected.ID)
	require.NoError(t, err)

	if d := cmp.Diff(expected, actual, test.IgnoreFields(test.IgnoredChunkFields...)); d != "" {
		t.Errorf("chunk mismatch (-want +got):\n%s", d)
	}
}

func TestInsertJob(t *testing.T) {
	var (
		ctx = context.Background()
		pg  = fixture.NewPostgres()
	)

	pg.Run(t, ctx)
	pg.InsertMinecraftVersion(t)
	pg.CreateRiverClient(t)

	c := fixture.Chunk()
	pg.CreateChunk(t, &c, fixture.CreateOptionsAll)

	riverJob := job.CreateImage{
		FlavorVersionID: "adawdddd",
		ServerVersion:   "111",
		OCIRegistry:     "3333",
	}

	err := pg.DB.InsertJob(ctx, c.Flavors[0].Versions[0].ID, string(resource.FlavorVersionBuildStatusBuildImage), riverJob)
	require.NoError(t, err)

	version, err := pg.DB.FlavorVersionByID(ctx, c.Flavors[0].Versions[0].ID)
	require.NoError(t, err)

	require.Equal(t, resource.FlavorVersionBuildStatusBuildImage, version.BuildStatus)

	rivertest.RequireInserted[*riverpgxv5.Driver, pgx.Tx, job.CreateImage](
		ctx,
		t,
		riverpgxv5.New(pg.Pool),
		riverJob,
		nil,
	)
}

func TestUpdateThumbnail(t *testing.T) {
	var (
		ctx = context.Background()
		pg  = fixture.NewPostgres()
	)

	pg.Run(t, ctx)
	pg.InsertMinecraftVersion(t)

	var (
		expectedHash = "some-hash"
		c            = fixture.Chunk()
	)

	pg.CreateChunk(t, &c, fixture.CreateOptionsAll)

	err := pg.DB.UpdateThumbnail(ctx, c.ID, expectedHash)
	require.NoError(t, err)

	var (
		actualHash = ""
		q          = `SELECT thumbnail_hash from chunks where id = $1`
	)

	err = pg.Pool.QueryRow(ctx, q, c.ID).Scan(&actualHash)
	require.NoError(t, err)

	cmp.Diff(actualHash, expectedHash)
}

func TestGetAllThumbnailHashes(t *testing.T) {
	var (
		ctx = context.Background()
		pg  = fixture.NewPostgres()
		c1  = fixture.Chunk(func(tmp *resource.Chunk) {
			tmp.ID = test.NewUUIDv7(t)
			tmp.Thumbnail.Hash = "h1"
		})
		c2 = fixture.Chunk(func(tmp *resource.Chunk) {
			tmp.ID = test.NewUUIDv7(t)
			tmp.Thumbnail.Hash = "h2"
		})
		null = fixture.Chunk()
	)

	pg.Run(t, ctx)
	pg.InsertMinecraftVersion(t)

	pg.CreateChunk(t, &c1, fixture.CreateOptionsAll)
	pg.CreateChunk(t, &c2, fixture.CreateOptionsAll)
	pg.CreateChunk(t, &null, fixture.CreateOptionsAll)

	_, err := pg.Pool.Exec(ctx, `UPDATE chunks SET thumbnail_hash = NULL WHERE id = $1`, null.ID)
	require.NoError(t, err)

	expected := map[string]string{
		c1.ID: "h1",
		c2.ID: "h2",
	}

	actual, err := pg.DB.AllChunkThumbnailHashes(ctx)
	require.NoError(t, err)

	if d := cmp.Diff(expected, actual); d != "" {
		t.Errorf("mismatch (-want +got):\n%s", d)
	}
}

func TestGetMinecraftVersion(t *testing.T) {
	var (
		ctx      = context.Background()
		pg       = fixture.NewPostgres()
		expected = resource.MinecraftVersion{
			Version:        "1.21.7",
			ImageURL:       "localhost/lol",
			CreatedAt:      time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
			ServerFlavorID: "019f0a7e-6e97-7f1e-9d9a-3a6a8e7f3b1a",
		}
	)

	pg.Run(t, ctx)

	_, err := pg.Pool.Exec(
		ctx,
		`INSERT INTO minecraft_versions (version, image_url, created_at, server_flavor_id) VALUES ($1, $2, $3, $4)`,
		expected.Version,
		expected.ImageURL,
		expected.CreatedAt,
		expected.ServerFlavorID,
	)
	require.NoError(t, err)

	actual, err := pg.DB.GetMinecraftVersionByVersion(ctx, "1.21.7")
	require.NoError(t, err)

	if d := cmp.Diff(expected, actual); d != "" {
		t.Errorf("mismatch (-want +got):\n%s", d)
	}
}

func TestMarkFlavorDeleted(t *testing.T) {
	var (
		ctx = context.Background()
		pg  = fixture.NewPostgres()
		c   = fixture.Chunk()
	)

	pg.Run(t, ctx)
	pg.InsertMinecraftVersion(t)
	pg.CreateChunk(t, &c, fixture.CreateOptionsAll)

	flavorID := c.Flavors[0].ID

	err := pg.DB.MarkFlavorDeleted(ctx, flavorID)
	require.NoError(t, err)

	var worked int
	err = pg.Pool.
		QueryRow(ctx, `SELECT 1 FROM flavors WHERE id = $1 AND deleted_at IS NOT NULL`, flavorID).
		Scan(&worked)
	require.NoError(t, err)

	require.Equalf(t, 1, worked, "expected deleted at to be not null")
}

func TestMarkChunkDeleted(t *testing.T) {
	var (
		ctx = context.Background()
		pg  = fixture.NewPostgres()
		c   = fixture.Chunk()
	)

	pg.Run(t, ctx)
	pg.InsertMinecraftVersion(t)
	pg.CreateChunk(t, &c, fixture.CreateOptionsAll)

	err := pg.DB.MarkChunkAndFlavorsDeleted(ctx, c.ID)
	require.NoError(t, err)

	var worked int
	err = pg.Pool.
		QueryRow(ctx, `SELECT 1 FROM chunks WHERE id = $1 AND deleted_at IS NOT NULL`, c.ID).
		Scan(&worked)
	require.NoError(t, err)

	require.Equalf(t, 1, worked, "expected chunk deleted_at to be not null")

	for _, f := range c.Flavors {
		var tmp int
		err = pg.Pool.
			QueryRow(ctx, `SELECT 1 FROM flavors WHERE id = $1 AND deleted_at IS NOT NULL`, f.ID).
			Scan(&tmp)
		require.NoError(t, err)

		require.Equalf(t, 1, tmp, "expected flavor deleted_at to be not null (%s)", f.Name)
	}
}

func TestListChunks(t *testing.T) {
	var (
		ctx = context.Background()
		pg  = fixture.NewPostgres()
		c1  = fixture.Chunk(func(tmp *resource.Chunk) {
			tmp.ID = test.NewUUIDv7(t)
			tmp.DeletedAt = new(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
		})
		c2 = fixture.Chunk(func(tmp *resource.Chunk) {
			tmp.ID = test.NewUUIDv7(t)
		})
		c3 = fixture.Chunk(func(tmp *resource.Chunk) {
			tmp.ID = test.NewUUIDv7(t)
		})
	)

	pg.Run(t, ctx)
	pg.InsertMinecraftVersion(t)

	pg.CreateChunk(t, &c1, fixture.CreateOptionsAll)
	pg.CreateChunk(t, &c2, fixture.CreateOptionsAll)
	pg.CreateChunk(t, &c3, fixture.CreateOptionsAll)

	expected := []resource.Chunk{
		c2, c3,
	}

	sort.Slice(expected, func(i, j int) bool {
		return strings.Compare(expected[i].ID, expected[j].ID) < 0
	})

	actual, err := pg.DB.ListChunks(ctx, 1, &expected[0].ID)
	require.NoError(t, err)
	require.Len(t, actual, 1)

	// sort so we have a consistent ordering to avoid flaky tests
	sort.Slice(actual, func(i, j int) bool {
		return strings.Compare(actual[i].ID, actual[j].ID) < 0
	})

	if d := cmp.Diff(expected[1:2], actual, test.IgnoreFields(test.IgnoredChunkFields...)); d != "" {
		t.Errorf("mismatch (-want +got):\n%s", d)
	}
}

func TestAllDeletedFlavors(t *testing.T) {
	var (
		ctx = context.Background()
		pg  = fixture.NewPostgres()
		c1  = fixture.Chunk(func(tmp *resource.Chunk) {
			tmp.ID = test.NewUUIDv7(t)
			tmp.DeletedAt = new(time.Now())
			tmp.Flavors[0].DeletedAt = new(time.Now())
		})
		c2 = fixture.Chunk(func(tmp *resource.Chunk) {
			tmp.ID = test.NewUUIDv7(t)
			tmp.DeletedAt = new(time.Now())
			tmp.Flavors[0].DeletedAt = new(time.Now())
		})
	)

	pg.Run(t, ctx)
	pg.InsertMinecraftVersion(t)

	pg.CreateChunk(t, &c1, fixture.CreateOptionsAll)
	pg.CreateChunk(t, &c2, fixture.CreateOptionsAll)

	actual, err := pg.DB.AllDeletedFlavors(ctx)
	require.NoError(t, err)

	expected := map[string]string{
		c1.Flavors[0].ID: c1.ID,
		c2.Flavors[0].ID: c2.ID,
	}

	require.Equal(t, expected, actual)
}

func TestFlavorIDByFlavorVersionByID(t *testing.T) {
	var (
		ctx = context.Background()
		pg  = fixture.NewPostgres()
		c   = fixture.Chunk()
	)

	pg.Run(t, ctx)
	pg.InsertMinecraftVersion(t)
	pg.CreateChunk(t, &c, fixture.CreateOptionsAll)

	actual, err := pg.DB.FlavorIDByFlavorVersionID(ctx, c.Flavors[0].Versions[0].ID)
	require.NoError(t, err)

	require.Equal(t, c.Flavors[0].ID, actual)
}

func TestFlavorByID(t *testing.T) {
	tests := []struct {
		name   string
		flavor resource.Flavor
	}{
		{
			name: "with versions and deleted_at timestamp",
			flavor: fixture.Flavor(func(tmp *resource.Flavor) {
				tmp.DeletedAt = new(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
			}),
		},
		{
			name: "without versions",
			flavor: fixture.Flavor(func(tmp *resource.Flavor) {
				tmp.Versions = []resource.FlavorVersion{}
			}),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				ctx = context.Background()
				pg  = fixture.NewPostgres()
				c   = fixture.Chunk(func(tmp *resource.Chunk) {
					tmp.Flavors = []resource.Flavor{
						tt.flavor,
					}
				})
			)

			pg.Run(t, ctx)
			pg.InsertMinecraftVersion(t)
			pg.CreateChunk(t, &c, fixture.CreateOptionsAll)

			expected := c.Flavors[0]

			for i := range expected.Versions {
				expected.Versions[i].FileHashes = nil // is not returned currently
			}

			actual, err := pg.DB.FlavorByID(ctx, expected.ID)
			require.NoError(t, err)

			if d := cmp.Diff(expected, actual, test.IgnoreFields("Versions.CreatedAt")); d != "" {
				t.Errorf("mismatch (-want +got):\n%s", d)
			}
		})
	}
}

func TestChunkByFlavorID(t *testing.T) {
	var (
		ctx = context.Background()
		pg  = fixture.NewPostgres()
	)

	pg.Run(t, ctx)
	pg.InsertMinecraftVersion(t)

	expected := fixture.Chunk(func(tmp *resource.Chunk) {
		tmp.DeletedAt = new(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	})

	pg.CreateChunk(t, &expected, fixture.CreateOptionsAll)

	actual, err := pg.DB.ChunkByFlavorID(ctx, expected.Flavors[0].ID)
	require.NoError(t, err)

	if d := cmp.Diff(expected, actual, test.IgnoreFields(test.IgnoredChunkFields...)); d != "" {
		t.Errorf("chunk mismatch (-want +got):\n%s", d)
	}
}
