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

type FlavorArch string

const (
	FlavorArchARM64 FlavorArch = "arm64"
	FlavorArchAMD64 FlavorArch = "amd64"
)

type Flavor struct {
	ID          string
	Name        string
	Description string
	Memory      string
	CPU         float64
	Arch        FlavorArch
}

type apiFlavor struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Memory      string     `json:"memory"`
	CPU         float64    `json:"cpu"`
	Arch        FlavorArch `json:"arch"`
}

func (f apiFlavor) toFlavor() Flavor {
	return Flavor{
		ID:          f.ID,
		Name:        f.Name,
		Description: f.Description,
		Memory:      f.Memory,
		CPU:         f.CPU,
		Arch:        f.Arch,
	}
}

type listFlavorsResponse struct {
	Flavors []apiFlavor `json:"flavors"`
}

func (c *httpClient) ListFlavors(ctx context.Context) ([]Flavor, error) {
	var resp listFlavorsResponse
	if _, err := c.do(ctx, http.MethodGet, "/server/v1alpha1/flavors", nil, &resp); err != nil {
		return nil, err
	}

	flavors := make([]Flavor, 0, len(resp.Flavors))
	for _, f := range resp.Flavors {
		flavors = append(flavors, f.toFlavor())
	}

	return flavors, nil
}

func (c *httpClient) GetFlavor(ctx context.Context, id string) (Flavor, error) {
	var resp apiFlavor
	if statusCode, err := c.do(ctx, http.MethodGet, "/server/v1alpha1/flavors/"+id, nil, &resp); err != nil {
		if statusCode == http.StatusNotFound {
			return Flavor{}, ErrFlavorNotFound
		}
		return Flavor{}, err
	}

	return resp.toFlavor(), nil
}
