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
	"flag"
	"fmt"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/spacechunks/explorer/controlplane/job"
	"github.com/spacechunks/explorer/controlplane/postgres"
	"github.com/spacechunks/explorer/internal/resource"
)

// noopCreateImageWorker exists only to satisfy river's requirement that a
// job kind be registered before it can be inserted. it is never actually
// run, since the client it's registered on is never started.
type noopCreateImageWorker struct {
	river.WorkerDefaults[job.CreateImage]
}

func (*noopCreateImageWorker) Work(context.Context, *river.Job[job.CreateImage]) error {
	return nil
}

type flavorVersion struct {
	FlavorVersionID string
	FlavorID        string
	FlavorName      string
	ChunkID         string
	ChunkName       string
	BaseImageURL    string
}

func main() {
	var (
		logger          = slog.New(slog.NewTextHandler(os.Stdout, nil))
		fs              = flag.NewFlagSet("rebuildimages", flag.ContinueOnError)
		pgConnString    = fs.String("postgres-dsn", "", "connection string in the form of postgres://[user[:password]@][netloc][:port][/dbname][?param1=value1&...]") //nolint:lll
		ociRegistry     = fs.String("oci-registry", "", "registry to push the rebuilt images to")
		flavorID        = fs.String("flavor-id", "", "only rebuild versions belonging to this flavor. mutually exclusive with -flavor-version-id") //nolint:lll
		flavorVersionID = fs.String("flavor-version-id", "", "only rebuild this specific flavor version. mutually exclusive with -flavor-id")      //nolint:lll
	)

	if err := fs.Parse(os.Args[1:]); err != nil {
		die(logger, "failed to parse flags", err)
	}

	if *pgConnString == "" {
		die(logger, "postgres-dsn is required", nil)
	}

	if *ociRegistry == "" {
		die(logger, "oci-registry is required", nil)
	}

	if *flavorID != "" && *flavorVersionID != "" {
		die(logger, "-flavor-id and -flavor-version-id are mutually exclusive", nil)
	}

	ctx := context.Background()

	pool, err := pgxpool.New(ctx, *pgConnString)
	if err != nil {
		die(logger, "failed to connect to database", err)
	}
	defer pool.Close()

	// an insert-only river client. it is never started, so no queues need
	// to be configured and the registered worker is never actually run.
	// river just requires the job kind to be registered before it can be
	// inserted. the control plane's own create_image worker is what picks
	// up and processes the jobs enqueued below.
	workers := river.NewWorkers()
	if err := river.AddWorkerSafely[job.CreateImage](workers, &noopCreateImageWorker{}); err != nil {
		die(logger, "failed to register worker", err)
	}

	riverClient, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Workers: workers,
	})
	if err != nil {
		die(logger, "failed to create river client", err)
	}

	db := postgres.NewDB(logger, pool)
	db.SetRiverClient(riverClient)

	versions, err := listFlavorVersions(ctx, pool, *flavorID, *flavorVersionID)
	if err != nil {
		die(logger, "failed to list flavor versions", err)
	}

	logger.Info("found flavor versions to rebuild", "count", len(versions))

	for _, v := range versions {
		if err := db.InsertJob(ctx, v.FlavorVersionID, string(resource.FlavorVersionBuildStatusBuildImage), job.CreateImage{
			FlavorVersionID: v.FlavorVersionID,
			BaseImage:       v.BaseImageURL,
			OCIRegistry:     *ociRegistry,
			ChunkID:         v.ChunkID,
			ChunkName:       v.ChunkName,
			FlavorID:        v.FlavorID,
			FlavorName:      v.FlavorName,
		}); err != nil {
			logger.Error(
				"failed to enqueue image rebuild",
				"flavor_version_id", v.FlavorVersionID,
				"chunk_name", v.ChunkName,
				"flavor_name", v.FlavorName,
				"err", err,
			)
			continue
		}

		logger.Info(
			"enqueued image rebuild",
			"flavor_version_id", v.FlavorVersionID,
			"chunk_name", v.ChunkName,
			"flavor_name", v.FlavorName,
		)
	}
}

// listFlavorVersions returns every flavor version matching the given
// filters. passing an empty string for flavorID or flavorVersionID means
// "don't filter on this".
func listFlavorVersions(
	ctx context.Context,
	pool *pgxpool.Pool,
	flavorID string,
	flavorVersionID string,
) ([]flavorVersion, error) {
	rows, err := pool.Query(ctx, `
		SELECT
			v.id,
			f.id,
			f.name,
			c.id,
			c.name,
			mv.image_url
		FROM flavor_versions v
		JOIN flavors f ON f.id = v.flavor_id
		JOIN chunks c ON c.id = f.chunk_id
		JOIN minecraft_versions mv ON mv.version = v.minecraft_version
		WHERE v.files_uploaded = true
		  AND f.deleted_at IS NULL
		  AND c.deleted_at IS NULL
		  AND (@flavor_id::uuid IS NULL OR f.id = @flavor_id::uuid)
		  AND (@flavor_version_id::uuid IS NULL OR v.id = @flavor_version_id::uuid)
		ORDER BY v.id
	`, pgx.NamedArgs{
		"flavor_id":         nullIfEmpty(flavorID),
		"flavor_version_id": nullIfEmpty(flavorVersionID),
	})
	if err != nil {
		return nil, fmt.Errorf("query flavor versions: %w", err)
	}
	defer rows.Close()

	var versions []flavorVersion
	for rows.Next() {
		var v flavorVersion
		if err := rows.Scan(
			&v.FlavorVersionID,
			&v.FlavorID,
			&v.FlavorName,
			&v.ChunkID,
			&v.ChunkName,
			&v.BaseImageURL,
		); err != nil {
			return nil, fmt.Errorf("scan flavor version: %w", err)
		}
		versions = append(versions, v)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return versions, nil
}

// nullIfEmpty returns nil for an empty string, so it can be used as a
// "no filter" value for a nullable query parameter.
func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func die(logger *slog.Logger, msg string, err error) {
	logger.Error(msg, "err", err)
	os.Exit(1)
}
