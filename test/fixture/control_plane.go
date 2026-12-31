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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"fmt"
	"log/slog"
	"os"
	"testing"
	"time"

	chunkv1alpha1 "github.com/spacechunks/explorer/api/chunk/v1alpha1"
	instancev1alpha1 "github.com/spacechunks/explorer/api/instance/v1alpha1"
	userv1alpha1 "github.com/spacechunks/explorer/api/user/v1alpha1"
	"github.com/spacechunks/explorer/controlplane"
	"github.com/spacechunks/explorer/internal/resource"
	"github.com/spacechunks/explorer/test"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
)

const (
	ControlPlaneAddr        = "localhost:9012"
	BaseImage               = "base-image:latest"
	ServerFlavorID          = "00000000-0000-0000-0000-000000000001"
	OAuthAllowedAudience    = "public-functest-client"
	OAuthTokenIssuer        = "http://localhost:3081"
	ResourcePackTemplateKey = "explorer/pack_template.zip"
	MaxChangeSetTarballSize = 1024
)

type ControlPlane struct {
	Postgres   *Postgres
	IDP        *IDP
	SigningKey *ecdsa.PrivateKey
}

func NewControlPlane(t *testing.T) ControlPlane {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	return ControlPlane{
		Postgres:   NewPostgres(),
		IDP:        NewIDP(),
		SigningKey: key,
	}
}

type ControlPlaneRunOption func(*ControlPlaneRunOptions)

type ControlPlaneRunOptions struct {
	OCIRegistryEndpoint string
	FakeS3Endpoint      string
	ServerAPIEndpoint   string
}

func WithOCIRegistryEndpoint(endpoint string) ControlPlaneRunOption {
	return func(opts *ControlPlaneRunOptions) {
		opts.OCIRegistryEndpoint = endpoint
	}
}

func WithFakeS3Endpoint(endpoint string) ControlPlaneRunOption {
	return func(opts *ControlPlaneRunOptions) {
		opts.FakeS3Endpoint = endpoint
	}
}

func WithServerAPIEndpoint(endpoint string) ControlPlaneRunOption {
	return func(opts *ControlPlaneRunOptions) {
		opts.ServerAPIEndpoint = endpoint
	}
}

func (c ControlPlane) Run(t *testing.T, opts ...ControlPlaneRunOption) {
	ctx := context.Background()

	c.Postgres.Run(t, ctx)
	c.IDP.Run(t)

	defaultOpts := ControlPlaneRunOptions{
		OCIRegistryEndpoint: "http://localhost:5000",
		FakeS3Endpoint:      "http://localhost:3080",
		ServerAPIEndpoint:   "http://localhost:3082",
	}

	for _, opt := range opts {
		opt(&defaultOpts)
	}

	// seed data that is globally needed
	_, err := c.Postgres.Pool.Exec(
		ctx,
		`INSERT INTO minecraft_versions (version, image_url, server_flavor_id) VALUES ($1, $2, $3)`,
		MinecraftVersion,
		fmt.Sprintf("%s/base-image:latest", defaultOpts.OCIRegistryEndpoint),
		ServerFlavorID,
	)
	require.NoError(t, err)

	// the default users main purpose at the moment is, multiple users
	// being in the database when testing (the default user + user created
	// by the test itself). we need this, because there was a bug where a
	// query returned the wrong result when multiple users were present. this
	// bug went undiscovered until later manual testing.
	_, err = c.Postgres.Pool.Exec(ctx, `
		INSERT INTO users
		    (id, nickname, idp_id, created_at, updated_at)
		VALUES
		    ('019a88ab-3240-7f61-b560-cc755d5572a0', 'default', 'default@example.com', now(), now())`,
	)
	require.NoError(t, err)

	var (
		logger = slog.New(slog.NewTextHandler(os.Stdout, nil)).With("service", "control-plane")
		server = controlplane.NewServer(
			logger, controlplane.Config{
				ListenAddr:                    ControlPlaneAddr,
				DBConnString:                  c.Postgres.ConnString,
				OCIRegistry:                   defaultOpts.OCIRegistryEndpoint,
				OCIRegistryUser:               OCIRegsitryUser,
				OCIRegistryPass:               OCIRegistryPass,
				ImageCacheDir:                 t.TempDir(),
				ImagePlatform:                 "",
				ImageStatusCheckInterval:      200 * time.Millisecond,
				CheckpointJobTimeout:          20 * time.Second,
				CheckpointStatusCheckInterval: 1 * time.Second,
				ServerAPIEndpoint:             defaultOpts.ServerAPIEndpoint,
				InstanceJobTimeout:            20 * time.Second,
				InstanceStatusCheckInterval:   200 * time.Millisecond,
				Bucket:                        Bucket,
				AccessKey:                     "accesskey",
				SecretKey:                     "secretkey",
				// should stay at 2 seconds so TestGetUploadURLRenews passes
				PresignedURLExpiry:            2 * time.Second,
				UsePathStyle:                  false,
				OAuthIssuer:                   c.IDP.Endpoint,
				OAuthJWKSURL:                  OAuthTokenIssuer + "/keys",
				OAuthAllowedAudience:          OAuthAllowedAudience,
				APITokenIssuer:                OAuthTokenIssuer,
				APITokenExpiry:                5 * time.Second,
				ThumbnailMaxSizeKB:            100,
				ResourcePackBuildInterval:     2 * time.Second,
				ResourcePackWorkingDir:        t.TempDir(),
				ResourcePackTemplateKey:       ResourcePackTemplateKey,
				ResourcePackItemTemplatePath:  "assets/spc/items/test/_template.json",
				ResourcePackModelTemplatePath: "assets/spc/models/item/test/_template.json",
				ResourcePackItemDir:           "assets/spc/items/test",
				ResourcePackModelDir:          "assets/spc/models/item/test",
				ResourcePackTextureDir:        "assets/spc/textures/item/test",
				ChangeSetTarballMaxSizeBytes:  MaxChangeSetTarballSize,
				ArchiveInterval:               5 * time.Second,
				CheckInstancesInterval:        5 * time.Second,
				DisableTracing:                true,
			})
	)

	t.Cleanup(func() {
		server.Stop()
	})

	go func() {
		require.NoError(t, server.Run(ctx))
	}()

	test.WaitServerReady(t, "tcp", ControlPlaneAddr, 20*time.Second)
}

// AddUserAPIKey generates a new signed api token for the given user id
// and creates a grpc metadata pair that will be added to the passed context.
func (c ControlPlane) AddUserAPIKey(t *testing.T, ctx *context.Context, u resource.User) {
	md := metadata.Pairs("authorization", c.IDP.AccessToken(t, WithUsername(u.Nickname)))
	out := metadata.NewOutgoingContext(*ctx, md)
	*ctx = out
}

func (c ControlPlane) ChunkClient(t *testing.T) chunkv1alpha1.ChunkServiceClient {
	conn, err := grpc.NewClient(
		ControlPlaneAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	return chunkv1alpha1.NewChunkServiceClient(conn)
}

func (c ControlPlane) InstanceClient(t *testing.T) instancev1alpha1.InstanceServiceClient {
	conn, err := grpc.NewClient(
		ControlPlaneAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	return instancev1alpha1.NewInstanceServiceClient(conn)
}

func (c ControlPlane) UserClient(t *testing.T) userv1alpha1.UserServiceClient {
	conn, err := grpc.NewClient(
		ControlPlaneAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	return userv1alpha1.NewUserServiceClient(conn)
}
