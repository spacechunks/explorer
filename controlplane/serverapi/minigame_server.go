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

package serverapi

import (
	"context"
	"net/http"
)

type State string

const (
	StatePending  State = "pending"
	StateCreating State = "creating"
	StateRunning  State = "running"
	StateUpdating State = "updating"
	StateDeleting State = "deleting"
	StateError    State = "error"
)

type Network struct {
	Address string
	Port    uint16
}

type MinigameServer struct {
	ID       string
	Name     string
	State    State
	FlavorID string
	ImageID  string
	Network  *Network
	Labels   map[string]string
}

type apiNetwork struct {
	Address string `json:"address"`
	Port    int    `json:"port"`
}

func (n apiNetwork) toNetwork() *Network {
	return &Network{
		Address: n.Address,
		Port:    uint16(n.Port),
	}
}

type apiMinigameServer struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	State    State             `json:"state"`
	FlavorID string            `json:"flavorId"`
	ImageID  string            `json:"imageId"`
	Network  *apiNetwork       `json:"network,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
}

func (s apiMinigameServer) toMinigameServer() MinigameServer {
	srv := MinigameServer{
		ID:       s.ID,
		Name:     s.Name,
		State:    s.State,
		FlavorID: s.FlavorID,
		ImageID:  s.ImageID,
		Labels:   s.Labels,
	}

	if s.Network != nil {
		srv.Network = s.Network.toNetwork()
	}

	return srv
}

type listMinigameServersResponse struct {
	MinigameServers []apiMinigameServer `json:"minigameServers"`
}

type getMinigameServerResponse struct {
	MinigameServer apiMinigameServer `json:"minigameServer"`
}

type createMinigameServerRequest struct {
	Name     string            `json:"name"`
	FlavorID string            `json:"flavorId"`
	ImageID  string            `json:"imageId"`
	Labels   map[string]string `json:"labels,omitempty"`
}

func (c *httpClient) ListMinigameServers(ctx context.Context) ([]MinigameServer, error) {
	var resp listMinigameServersResponse
	if _, err := c.do(ctx, http.MethodGet, "/server/v1alpha1/minigame-servers", nil, &resp); err != nil {
		return nil, err
	}

	servers := make([]MinigameServer, 0, len(resp.MinigameServers))
	for _, s := range resp.MinigameServers {
		servers = append(servers, s.toMinigameServer())
	}

	return servers, nil
}

func (c *httpClient) CreateMinigameServer(
	ctx context.Context,
	name string,
	flavorID string,
	imageID string,
	labels map[string]string,
) (string, error) {
	var resp jobCreateResponse
	if _, err := c.do(ctx, http.MethodPost, "/server/v1alpha1/minigame-servers", createMinigameServerRequest{
		Name:     name,
		FlavorID: flavorID,
		ImageID:  imageID,
		Labels:   labels,
	}, &resp); err != nil {
		return "", err
	}

	return resp.Job.ResourceId, nil
}

func (c *httpClient) GetMinigameServer(ctx context.Context, id string) (MinigameServer, error) {
	var resp getMinigameServerResponse
	if statusCode, err := c.do(ctx, http.MethodGet, "/server/v1alpha1/minigame-servers/"+id, nil, &resp); err != nil {
		if statusCode == http.StatusNotFound {
			return MinigameServer{}, ErrServerNotFound
		}
		return MinigameServer{}, err
	}

	return resp.MinigameServer.toMinigameServer(), nil
}

func (c *httpClient) DeleteMinigameServer(ctx context.Context, id string) error {
	statusCode, err := c.do(ctx, http.MethodDelete, "/server/v1alpha1/minigame-servers/"+id, nil, nil)
	if err != nil && statusCode != http.StatusNotFound {
		return err
	}
	return nil
}
