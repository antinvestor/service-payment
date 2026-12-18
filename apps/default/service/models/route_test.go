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

package models_test

import (
	"testing"

	"github.com/pitabwire/frame/v3/data"
	"github.com/stretchr/testify/assert"

	"github.com/antinvestor/service-payments/apps/default/service/models"
)

func TestRoutePublicURICarriesNoCredential(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ uri, want string }{
		"no credential":       {"mem://payments.rx.sandbox", "mem://payments.rx.sandbox"},
		"user and password":   {"nats://rx-user:s3cret@queue:4222?jetstream=true&subject=svc.receipts", "nats://queue:4222?jetstream=true&subject=svc.receipts"},
		"bare token":          {"nats://s3cret@queue:4222?subject=svc.receipts", "nats://queue:4222?subject=svc.receipts"},
		"credential in query": {"ce+https://sink/in?token=s3cret&type=t", "ce+https://sink/in?token=xxxxx&type=t"},
		"unescaped password":  {"nats://u:s3/cret@queue:4222?subject=a", "nats://queue:4222?subject=a"},
		"not a uri":           {"nats://que ue:4222", ""},
		"empty":               {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := (&models.Route{URI: tt.uri}).PublicURI()
			assert.Equal(t, tt.want, got)
			assert.NotContains(t, got, "cret")
			assert.NotContains(t, got, "rx-user")
		})
	}
}

func TestRouteOffers(t *testing.T) {
	t.Parallel()
	destination := func(change func(*models.Route)) *models.Route {
		r := &models.Route{
			BaseModel: data.BaseModel{ID: "dest", TenantID: "t1", PartitionID: "p1"},
			RouteType: models.RouteTypeAny, Mode: models.RouteModeReceive, URI: "mem://dest",
		}
		if change != nil {
			change(r)
		}
		return r
	}
	route := func(change func(*models.Route)) *models.Route {
		r := &models.Route{
			BaseModel: data.BaseModel{ID: "route", TenantID: "t1", PartitionID: "p1", CreatedBy: "admin"},
			RouteType: "msisdn", Mode: models.RouteModeReceive, DestinationID: "dest",
		}
		if change != nil {
			change(r)
		}
		return r
	}
	for name, tt := range map[string]struct {
		destination, route *models.Route
		want               bool
	}{
		"own partition, direction and type": {destination(nil), route(nil), true},
		"both directions": {
			destination(func(r *models.Route) { r.Mode = models.RouteModeTransceive }),
			route(func(r *models.Route) { r.Mode = models.RouteModeTransmit }), true,
		},
		"same type":         {destination(func(r *models.Route) { r.RouteType = "msisdn" }), route(nil), true},
		"another type":      {destination(func(r *models.Route) { r.RouteType = "email" }), route(nil), false},
		"another direction": {destination(nil), route(func(r *models.Route) { r.Mode = models.RouteModeTransmit }), false},
		"one direction for a route of both": {
			destination(nil), route(func(r *models.Route) { r.Mode = models.RouteModeTransceive }), false,
		},
		"another partition":    {destination(nil), route(func(r *models.Route) { r.PartitionID = "p2" }), false},
		"another tenant":       {destination(nil), route(func(r *models.Route) { r.TenantID = "t2" }), false},
		"no tenancy at all":    {destination(func(r *models.Route) { r.BaseModel = data.BaseModel{} }), route(func(r *models.Route) { r.BaseModel = data.BaseModel{} }), false},
		"made by a person":     {destination(func(r *models.Route) { r.CreatedBy = "admin" }), route(nil), false},
		"not a destination":    {destination(func(r *models.Route) { r.DestinationID = "other" }), route(nil), false},
		"no uri to publish to": {destination(func(r *models.Route) { r.URI = "" }), route(nil), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.destination.Offers(tt.route))
		})
	}
}
