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
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spacechunks/explorer/controlplane/blob"
	"github.com/spacechunks/explorer/controlplane/job"
	"github.com/spacechunks/explorer/internal/file"
	"github.com/spacechunks/explorer/internal/ptr"
	"github.com/spacechunks/explorer/internal/resource"
	"github.com/spacechunks/explorer/test"
	"github.com/spacechunks/explorer/test/fixture"
	"github.com/spacechunks/explorer/test/functional/controlplane/testdata"
	"github.com/stretchr/testify/require"
)

const imageWorkerServerVersion = "1.20.4"

// buildServerTarGz builds a server tarball in the shape the image worker
// expects: server.jar at the root and, optionally, plugin files under
// plugins/, both relative to the server root.
func buildServerTarGz(t *testing.T) []byte {
	var buf bytes.Buffer

	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)

	files := map[string]string{
		"server.jar":              "fake-server-jar",
		"plugins/test-plugin.jar": "fake-plugin-jar",
	}

	for name, content := range files {
		require.NoError(t, tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg,
			Name:     name,
			Size:     int64(len(content)),
			Mode:     0644,
		}))

		_, err := tw.Write([]byte(content))
		require.NoError(t, err)
	}

	require.NoError(t, tw.Close())
	require.NoError(t, gzw.Close())

	return buf.Bytes()
}

func imageWorkerSetup(
	t *testing.T,
	ctx context.Context,
	c *resource.Chunk,
	changeSet []byte,
) (*fixture.Postgres, *fixture.FakeServerAPI) {
	var (
		pg            = fixture.NewPostgres()
		fakeServerAPI = fixture.NewFakeServerAPI(t)
		fakes3        = fixture.RunFakeS3(t)
	)

	pg.Run(t, ctx)
	pg.CreateRiverClient(t, fixture.WithRiverServerAPIEndpoint(fakeServerAPI.URL))
	pg.InsertMinecraftVersion(t)
	pg.CreateChunk(t, c, fixture.CreateOptionsAll)

	fakes3.UploadObject(t, blob.ServerKey(imageWorkerServerVersion), buildServerTarGz(t))
	fakes3.UploadObject(t, blob.ChangeSetKey(c.Flavors[0].Versions[0].ID), changeSet)

	return pg, fakeServerAPI
}

func TestImageWorkerCreatesImageWithNoMissingFiles(t *testing.T) {
	var (
		ctx        = context.Background()
		fileHashes = testdata.ComputeFileHashes(t, "./testdata/serverdata")
		c          = ptr.Pointer(fixture.Chunk(func(tmp *resource.Chunk) {
			tmp.Flavors[0].Versions[0].FileHashes = fileHashes
		}))
	)

	pg, fakeServerAPI := imageWorkerSetup(t, ctx, c, testdata.FullChangeSetFile)

	flavorVersionID := c.Flavors[0].Versions[0].ID

	err := pg.DB.InsertJob(ctx, flavorVersionID, string(resource.FlavorVersionBuildStatusBuildImage), job.CreateImage{
		FlavorVersionID: flavorVersionID,
		ServerVersion:   imageWorkerServerVersion,
		OCIRegistry:     "example.com",
	})
	require.NoError(t, err)

	checkImageCreated(t, ctx, pg, fakeServerAPI, flavorVersionID)
	requireImageUploaded(t, fakeServerAPI, flavorVersionID)
}

func TestImageWorkerCreatesImageWithMissingFilesDownloadedFromBlobStore(t *testing.T) {
	var (
		ctx        = context.Background()
		fileHashes = testdata.ComputeFileHashes(t, "./testdata/serverdata")
		c          = ptr.Pointer(fixture.Chunk(func(tmp *resource.Chunk) {
			f, err := os.Open("./testdata/testfile1.txt")
			require.NoError(t, err)

			defer f.Close()

			hash, err := file.ComputeHashStr(f)
			require.NoError(t, err)

			fileHashes = append(fileHashes, file.Hash{
				Path: "testfile1.txt",
				Hash: hash,
			})
			tmp.Flavors[0].Versions[0].FileHashes = fileHashes
		}))
	)

	pg, fakeServerAPI := imageWorkerSetup(t, ctx, c, testdata.AddTestFileChangeSet)

	var (
		flavorVersionID = c.Flavors[0].Versions[0].ID
		store           = blob.NewS3Store(fixture.Bucket, fixture.NewS3Client(t, ctx), nil)
		objs            = make([]blob.Object, 0)
	)

	err := filepath.WalkDir("./testdata/serverdata", func(path string, d fs.DirEntry, _ error) error {
		if d.IsDir() {
			return nil
		}

		obj, err := blob.NewFromFile(path)
		require.NoError(t, err)

		objs = append(objs, obj)
		return nil
	})
	require.NoError(t, err)

	err = store.PutBlob(ctx, blob.CASKeyPrefix, objs)
	require.NoError(t, err)

	err = pg.DB.InsertJob(ctx, flavorVersionID, string(resource.FlavorVersionBuildStatusBuildImage), job.CreateImage{
		FlavorVersionID: flavorVersionID,
		ServerVersion:   imageWorkerServerVersion,
		OCIRegistry:     "example.com",
	})
	require.NoError(t, err)

	checkImageCreated(t, ctx, pg, fakeServerAPI, flavorVersionID)
	requireImageUploaded(t, fakeServerAPI, flavorVersionID)
}

// TestImageWorkerReusesExistingImage ensures that if an image with a name
// matching the flavor version id already exists on the server api, the
// worker reuses it instead of creating a duplicate.
func TestImageWorkerReusesExistingImage(t *testing.T) {
	var (
		ctx        = context.Background()
		fileHashes = testdata.ComputeFileHashes(t, "./testdata/serverdata")
		c          = ptr.Pointer(fixture.Chunk(func(tmp *resource.Chunk) {
			tmp.Flavors[0].Versions[0].FileHashes = fileHashes
		}))
	)

	pg, fakeServerAPI := imageWorkerSetup(t, ctx, c, testdata.FullChangeSetFile)

	flavorVersionID := c.Flavors[0].Versions[0].ID

	existing := fakeServerAPI.CreateExistingImage(t, flavorVersionID)

	err := pg.DB.InsertJob(ctx, flavorVersionID, string(resource.FlavorVersionBuildStatusBuildImage), job.CreateImage{
		FlavorVersionID: flavorVersionID,
		ServerVersion:   imageWorkerServerVersion,
		OCIRegistry:     "example.com",
	})
	require.NoError(t, err)

	checkImageCreated(t, ctx, pg, fakeServerAPI, flavorVersionID)

	images := fakeServerAPI.Images()
	require.Len(t, images, 1, "worker must not have created a duplicate image")
	require.Equal(t, existing.ID, images[0].ID)
	require.Empty(t, images[0].Uploaded, "worker must not re-upload an already uploaded image")

	version, err := pg.DB.FlavorVersionByID(ctx, flavorVersionID)
	require.NoError(t, err)
	require.Equal(t, existing.ID, version.ImageID)
}

// TestImageWorkerFailsWhenImageEntersErrorState ensures that if the image
// enters state "error" after being uploaded, the worker fails the job
// instead of marking the flavor version build as completed.
func TestImageWorkerFailsWhenImageEntersErrorState(t *testing.T) {
	var (
		ctx        = context.Background()
		fileHashes = testdata.ComputeFileHashes(t, "./testdata/serverdata")
		c          = ptr.Pointer(fixture.Chunk(func(tmp *resource.Chunk) {
			tmp.Flavors[0].Versions[0].FileHashes = fileHashes
		}))
	)

	pg, fakeServerAPI := imageWorkerSetup(t, ctx, c, testdata.FullChangeSetFile)

	flavorVersionID := c.Flavors[0].Versions[0].ID

	fakeServerAPI.FailImageUpload(flavorVersionID)

	err := pg.DB.InsertJob(ctx, flavorVersionID, string(resource.FlavorVersionBuildStatusBuildImage), job.CreateImage{
		FlavorVersionID: flavorVersionID,
		ServerVersion:   imageWorkerServerVersion,
		OCIRegistry:     "example.com",
	})
	require.NoError(t, err)

	// the job gets retried a few times before being given up on, so this
	// needs more headroom than checkImageCreated's happy-path timeout.
	var (
		timeoutCtx, cancel = context.WithTimeout(ctx, 40*time.Second)
		ticker             = time.NewTicker(1 * time.Second)
	)

	defer cancel()

	for {
		select {
		case <-timeoutCtx.Done():
			t.Fatal("timout reached")
			return
		case <-ticker.C:
			version, err := pg.DB.FlavorVersionByID(ctx, flavorVersionID)
			require.NoError(t, err)

			switch version.BuildStatus {
			case resource.FlavorVersionBuildStatusCompleted:
				t.Fatal("build must not succeed if the image entered state error")
				return
			case resource.FlavorVersionBuildStatusBuildImageFailed:
				return
			default:
				continue
			}
		}
	}
}

func requireImageUploaded(t *testing.T, fakeServerAPI *fixture.FakeServerAPI, flavorVersionID string) {
	images := fakeServerAPI.Images()
	idx := slices.IndexFunc(images, func(img fixture.FakeServerAPIImage) bool {
		return img.Name == flavorVersionID
	})
	require.NotEqual(t, -1, idx, "expected an image named after the flavor version id to exist")
	require.NotEmpty(t, images[idx].Uploaded, "expected image contents to have been uploaded")
}

func TestResourcePackWorkerRunsSuccessfully(t *testing.T) {
	var (
		ctx             = context.Background()
		itemTemplate    = `{"model":{"type":"minecraft:model","model":"spacechunks:item/spc/test/{chunk_id}"}}`
		modelTemplate   = `{"parent":"spacechunks:item/explorer/chunk_viewer/flat_ui_element","textures":{"layer0":"spacechunks:item/spc/test/{chunk_id}"}}` //nolint:lll
		templatePack, _ = test.CreateResourcePackZip(t, map[string]string{
			"assets/spc/items/test/_template.json":       itemTemplate,
			"assets/spc/models/item/test/_template.json": modelTemplate,
		})
		c1 = fixture.Chunk(func(tmp *resource.Chunk) {
			tmp.ID = test.NewUUIDv7(t)
			tmp.Thumbnail = resource.Thumbnail{
				Hash: "id1",
			}
		})
		c2 = fixture.Chunk(func(tmp *resource.Chunk) {
			tmp.ID = test.NewUUIDv7(t)
			tmp.Thumbnail = resource.Thumbnail{
				Hash: "id2",
			}
		})

		fakes3 = fixture.RunFakeS3(t)
		cp     = fixture.NewControlPlane(t)
	)

	fakes3.UploadObject(t, fixture.ResourcePackTemplateKey, templatePack.Bytes())
	fakes3.UploadObject(t, blob.CASKeyPrefix+"/"+"id1", []byte(""))
	fakes3.UploadObject(t, blob.CASKeyPrefix+"/"+"id2", []byte(""))

	cp.Run(t)

	cp.Postgres.CreateChunk(t, &c1, fixture.CreateOptionsAll)
	cp.Postgres.CreateChunk(t, &c2, fixture.CreateOptionsAll)

	// wait a second here, so the resource pack worker actually picked up
	// all the chunks. if we don't wait we could run into the problem that
	// no chunk has been processed, because the cp.Run() will cause the job
	// to directly start. sometimes CreateChunk is fast enough and the chunks
	// are already in the database, sometimes not.
	time.Sleep(1 * time.Second)

	_, expectedHash := test.CreateResourcePackZip(t, map[string]string{
		// items
		"assets/spc/items/test/_template.json":              itemTemplate,
		fmt.Sprintf("assets/spc/items/test/%s.json", c1.ID): strings.ReplaceAll(itemTemplate, "{chunk_id}", c1.ID),
		fmt.Sprintf("assets/spc/items/test/%s.json", c2.ID): strings.ReplaceAll(itemTemplate, "{chunk_id}", c2.ID),

		// models
		"assets/spc/models/item/test/_template.json":              modelTemplate,
		fmt.Sprintf("assets/spc/models/item/test/%s.json", c1.ID): strings.ReplaceAll(modelTemplate, "{chunk_id}", c1.ID),
		fmt.Sprintf("assets/spc/models/item/test/%s.json", c2.ID): strings.ReplaceAll(modelTemplate, "{chunk_id}", c2.ID),

		// textures
		fmt.Sprintf("assets/spc/textures/item/test/%s.png", c1.ID): "",
		fmt.Sprintf("assets/spc/textures/item/test/%s.png", c2.ID): "",
	})

	var (
		timeoutCtx, cancel = context.WithTimeout(ctx, 20*time.Second)
		ticker             = time.NewTicker(1 * time.Second)
	)

	defer cancel()

	for {
		select {
		case <-timeoutCtx.Done():
			t.Fatal("timout reached")
			return
		case <-ticker.C:
			key := "explorer/latest.zip"
			if !fakes3.ObjectExists(t, key) {
				t.Log("waiting for object", key)
				continue
			}
			data, metadata := fakes3.GetObject(t, key)

			actualHash := fmt.Sprintf("%x", sha1.Sum(data))

			require.Equal(t, expectedHash, actualHash, "sha1 of binary doesnt match")
			require.Equal(t, expectedHash, metadata["sha1"], "sha1 in metadata does not match")

			return
		}
	}
}

func checkImageCreated(
	t *testing.T,
	ctx context.Context,
	pg *fixture.Postgres,
	fakeServerAPI *fixture.FakeServerAPI,
	flavorVersionID string,
) {
	var (
		timeoutCtx, cancel = context.WithTimeout(ctx, 20*time.Second)
		ticker             = time.NewTicker(1 * time.Second)
	)

	defer cancel()

	for {
		select {
		case <-timeoutCtx.Done():
			t.Fatal("timout reached")
			return
		case <-ticker.C:
			version, err := pg.DB.FlavorVersionByID(ctx, flavorVersionID)
			require.NoError(t, err)

			switch version.BuildStatus {
			case resource.FlavorVersionBuildStatusBuildImageFailed:
				t.Fatal("image build failed")
				return
			case resource.FlavorVersionBuildStatusCompleted:
				images := fakeServerAPI.Images()
				idx := slices.IndexFunc(images, func(img fixture.FakeServerAPIImage) bool {
					return img.Name == flavorVersionID
				})
				require.NotEqual(t, -1, idx, "expected an image named after the flavor version id to exist")
				require.Equal(t, images[idx].ID, version.ImageID)
				require.Equal(t, "created", images[idx].State, "expected image to have been uploaded")

				return
			default:
				continue
			}
		}
	}
}
