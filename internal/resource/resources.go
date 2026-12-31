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

package resource

import (
	"time"

	"github.com/spacechunks/explorer/internal/file"
)

const (
	MaxChunkTags                = 4
	MaxChunkNameChars           = 50
	MaxChunkDescriptionChars    = 100
	MaxChunkThumbnailDimensions = 512
)

/*
 * chunk-related types
 */

type Chunk struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Tags        []string   `json:"tags"`
	Flavors     []Flavor   `json:"flavors"`
	Owner       User       `json:"owner"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	Thumbnail   Thumbnail  `json:"thumbnail"`
	DeletedAt   *time.Time `json:"deletedAt"`
}

type Thumbnail struct {
	Hash string
}

/*
 * flavor-related types
 */

type FlavorVersionBuildStatus string

const (
	FlavorVersionBuildStatusPending               FlavorVersionBuildStatus = "PENDING"
	FlavorVersionBuildStatusBuildImage            FlavorVersionBuildStatus = "IMAGE_BUILD"
	FlavorVersionBuildStatusBuildCheckpoint       FlavorVersionBuildStatus = "CHECKPOINT_BUILD"
	FlavorVersionBuildStatusBuildImageFailed      FlavorVersionBuildStatus = "IMAGE_BUILD_FAILED"
	FlavorVersionBuildStatusBuildCheckpointFailed FlavorVersionBuildStatus = "CHECKPOINT_BUILD_FAILED"
	FlavorVersionBuildStatusCompleted             FlavorVersionBuildStatus = "COMPLETED"
)

type Flavor struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Versions  []FlavorVersion `json:"versions"`
	CreatedAt time.Time       `json:"createdAt"`
	UpdatedAt time.Time       `json:"updatedAt"`
	DeletedAt *time.Time      `json:"deletedAt"`
}

type FlavorVersionDiff struct {
	Added   []file.Hash
	Removed []file.Hash
	Changed []file.Hash
}

type FlavorVersion struct {
	ID                     string                   `json:"id"`
	Version                string                   `json:"version"`
	MinecraftVersion       string                   `json:"minecraftVersion"`
	Hash                   string                   `json:"hash"`
	FileHashes             []file.Hash              `json:"fileHashes"`
	FilesUploaded          bool                     `json:"filesUploaded"`
	BuildStatus            FlavorVersionBuildStatus `json:"buildStatus"`
	CreatedAt              time.Time                `json:"createdAt"`
	PresignedURLExpiryDate *time.Time               `json:"presignedURLExpiryDate"`
	PresignedURL           *string                  `json:"presignedURL"`
	MinPlayers             uint32                   `json:"minPlayers"`
	MaxPlayers             uint32                   `json:"maxPlayers"`
	ImageID                string                   `json:"imageId"`
}

/*
 * user-related types
 */

type User struct {
	ID        string    `json:"id"`
	Nickname  string    `json:"nickname"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	IDPID     string    `json:"idpID"`
}

/*
 * instance-related types
 */

type Instance struct {
	ID            string
	Chunk         Chunk
	FlavorVersion FlavorVersion
	Flavor        Flavor
	Address       string
	State         InstanceState
	Port          *uint16
	Owner         User
	CreatedAt     time.Time
	UpdatedAt     time.Time
	OrderedBy     string

	// ServerID is the id of the server returned by the server api
	// (see controlplane/serverapi). it is nil until the server has
	// been created.
	ServerID *string
}

type InstanceStatusReport struct {
	InstanceID string
	State      InstanceState
	Port       uint16
}

// InstanceServerRef associates an instance with the id of the server
// created for it via the server api (see controlplane/serverapi).
type InstanceServerRef struct {
	InstanceID string
	ServerID   string
}

type InstanceState string

const (
	InstanceStatePending   InstanceState = "PENDING"
	InstanceStateCreating  InstanceState = "CREATING"
	InstanceStateRunning   InstanceState = "RUNNING"
	InstanceStateDeleting  InstanceState = "DELETING"
	InstanceStateDeleted   InstanceState = "DELETED"
	InstanceCreationFailed InstanceState = "CREATION_FAILED"
)

/*
 * minecraft version
 */

type MinecraftVersion struct {
	Version        string    `json:"version"`
	ImageURL       string    `json:"imageURL"`
	CreatedAt      time.Time `json:"createdAt"`
	ServerFlavorID string    `json:"serverFlavorId"`
}
