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
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/default/service/models"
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
	routes  map[string]*models.Route
	lookups int
	err     error
}

func (f *fakeRoutes) GetByID(_ context.Context, id string) (*models.Route, error) {
	f.lookups++
	if f.err != nil {
		return nil, f.err
	}
	r, ok := f.routes[id]
	if !ok {
		return nil, errors.New("record not found")
	}
	return r, nil
}

func route(id, uri string) *models.Route {
	r := &models.Route{BaseModel: data.BaseModel{ID: id}, URI: uri}
	return r
}

func TestEnsureRoutePublisher(t *testing.T) {
	addErr := errors.New("open topic")
	repoErr := errors.New("db down")
	tests := []struct {
		name        string
		routeID     string
		known       map[string]string
		routes      map[string]*models.Route
		repoErr     error
		addErr      error
		wantErr     error
		wantErrText string
		wantAdded   []string
		wantLookups int
	}{
		{
			name:        "a route used for the first time gets its publisher at the route's uri",
			routeID:     "rx-stawidev-sandbox",
			known:       map[string]string{},
			routes:      map[string]*models.Route{"rx-stawidev-sandbox": route("rx-stawidev-sandbox", "mem://payments.rx.stawidev")},
			wantAdded:   []string{"rx-stawidev-sandbox=mem://payments.rx.stawidev"},
			wantLookups: 1,
		},
		{
			name:        "a publisher already registered is used as is, without reading the route",
			routeID:     "rx-opportunities",
			known:       map[string]string{"rx-opportunities": "nats://x"},
			routes:      map[string]*models.Route{},
			wantLookups: 0,
		},
		{
			name:        "an unknown route is an error, nothing registered",
			routeID:     "rx-missing",
			known:       map[string]string{},
			routes:      map[string]*models.Route{},
			wantErrText: "load route rx-missing",
			wantLookups: 1,
		},
		{
			name:        "a failed route read is returned for redelivery",
			routeID:     "rx-stawidev-sandbox",
			known:       map[string]string{},
			repoErr:     repoErr,
			wantErr:     repoErr,
			wantLookups: 1,
		},
		{
			name:        "a publisher that cannot be opened is returned for redelivery",
			routeID:     "rx-stawidev-sandbox",
			known:       map[string]string{},
			routes:      map[string]*models.Route{"rx-stawidev-sandbox": route("rx-stawidev-sandbox", "mem://payments.rx.stawidev")},
			addErr:      addErr,
			wantErr:     addErr,
			wantLookups: 1,
		},
		{
			name:        "a payment without a route is an error",
			routeID:     "",
			known:       map[string]string{},
			wantErrText: "no route id provided",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pubs := &fakePublishers{known: tc.known, addErr: tc.addErr}
			routes := &fakeRoutes{routes: tc.routes, err: tc.repoErr}

			err := ensureRoutePublisher(t.Context(), pubs, routes, tc.routeID)

			switch {
			case tc.wantErr != nil:
				require.ErrorIs(t, err, tc.wantErr)
			case tc.wantErrText != "":
				require.ErrorContains(t, err, tc.wantErrText)
			default:
				require.NoError(t, err)
				_, getErr := pubs.GetPublisher(tc.routeID)
				require.NoError(t, getErr, "the route's publisher is registered afterwards")
			}
			assert.Equal(t, tc.wantAdded, pubs.added)
			assert.Equal(t, tc.wantLookups, routes.lookups)
		})
	}
}
