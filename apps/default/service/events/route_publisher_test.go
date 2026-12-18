// Copyright 2023-2026 Ant Investor Ltd
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package events

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/apps/default/service/repository"
)

// fakePublishers mirrors Frame v3's queue manager: an unknown reference is
// "publisher <ref> not found" and AddPublisher registers one.
type fakePublishers struct {
	known  map[string]string
	added  []string
	addErr error
}

func (f *fakePublishers) GetPublisher(reference string) (queue.Publisher, error) {
	if _, ok := f.known[reference]; ok {
		return &fakePublisher{ref: reference}, nil
	}
	return nil, fmt.Errorf("publisher %s not found", reference)
}

func (f *fakePublishers) AddPublisher(_ context.Context, reference string, queueURL string) error {
	if f.addErr != nil {
		return f.addErr
	}
	f.known[reference] = queueURL
	f.added = append(f.added, reference+"="+queueURL)
	return nil
}

// fakePublisher is a registered publisher (only its presence matters here).
type fakePublisher struct {
	queue.Publisher

	ref string
}

type fakeRoutes struct {
	routes map[string]*models.Route
	err    error
}

func (f *fakeRoutes) GetByID(_ context.Context, id string) (*models.Route, error) {
	if f.err != nil {
		return nil, f.err
	}
	r, ok := f.routes[id]
	if !ok {
		return nil, gorm.ErrRecordNotFound
	}
	return r, nil
}

const declaredURI = "nats://user:s3cret@queue:4222?subject=receipts"

func declaredRoute(id string) *models.Route {
	return &models.Route{
		BaseModel: data.BaseModel{ID: id, TenantID: "t1", PartitionID: "p1"},
		RouteType: models.RouteTypeAny, Mode: models.RouteModeReceive, URI: declaredURI,
	}
}

func chosenRoute(id, destinationID string) *models.Route {
	r := declaredRoute(id)
	r.URI, r.CreatedBy, r.DestinationID = "", "admin", destinationID
	return r
}

func TestEnsureRoutePublisher(t *testing.T) {
	addErr := errors.New("open topic " + declaredURI)
	repoErr := errors.New("db down")
	authored := declaredRoute("own-uri")
	authored.CreatedBy = "admin"
	stored := map[string]*models.Route{
		"declared": declaredRoute("declared"),
		"chosen":   chosenRoute("chosen", "declared"),
		"dangling": chosenRoute("dangling", "missing"),
		"own-uri":  authored,
	}
	tests := []struct {
		name        string
		routeID     string
		mode        string
		partition   string
		known       map[string]string
		repoErr     error
		addErr      error
		wantRef     string
		wantErr     error
		wantErrText string
		wantAdded   []string
	}{
		{
			name: "a declared route gets its publisher at its uri", routeID: "declared",
			wantRef: "declared", wantAdded: []string{"declared=" + declaredURI},
		},
		{
			name: "a chosen route uses its destination's publisher", routeID: "chosen",
			wantRef: "declared", wantAdded: []string{"declared=" + declaredURI},
		},
		{
			name: "a publisher already registered is used as is", routeID: "chosen",
			known: map[string]string{"declared": declaredURI}, wantRef: "declared",
		},
		{
			name: "a refused route is refused though a publisher has its id", routeID: "own-uri",
			known: map[string]string{"own-uri": "mem://elsewhere"}, wantErr: repository.ErrRouteRefused,
		},
		{name: "a destination that does not exist is refused", routeID: "dangling", wantErr: repository.ErrRouteRefused},
		{
			name: "another partition's route is refused", routeID: "declared", partition: "p2",
			wantErr: repository.ErrRouteRefused,
		},
		{
			name: "the other direction is refused", routeID: "declared", mode: models.RouteModeTransmit,
			wantErr: repository.ErrRouteRefused,
		},
		{name: "an unknown route is an error, nothing registered", routeID: "missing", wantErrText: "load route missing"},
		{name: "a failed route read is returned for redelivery", routeID: "declared", repoErr: repoErr, wantErr: repoErr},
		{
			name: "a publisher that cannot be opened is returned for redelivery", routeID: "declared",
			addErr: addErr, wantErr: addErr,
		},
		{name: "a payment without a route is an error", wantErrText: "no route id provided"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.known == nil {
				tc.known = map[string]string{}
			}
			pubs := &fakePublishers{known: tc.known, addErr: tc.addErr}
			payment := &models.Payment{
				BaseModel: data.BaseModel{ID: "pay", TenantID: "t1", PartitionID: cmp.Or(tc.partition, "p1")},
				RouteID:   tc.routeID,
			}

			ref, err := ensureRoutePublisher(t.Context(), pubs, &fakeRoutes{routes: stored, err: tc.repoErr},
				cmp.Or(tc.mode, models.RouteModeReceive), payment)

			switch {
			case tc.wantErr != nil:
				require.ErrorIs(t, err, tc.wantErr)
			case tc.wantErrText != "":
				require.ErrorContains(t, err, tc.wantErrText)
			default:
				require.NoError(t, err)
			}
			if err != nil {
				assert.NotContains(t, err.Error(), "s3cret")
			}
			assert.Equal(t, tc.wantRef, ref)
			assert.Equal(t, tc.wantAdded, pubs.added)
		})
	}
}
