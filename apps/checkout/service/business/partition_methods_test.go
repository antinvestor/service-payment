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

package business_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	settingsv1 "buf.build/gen/go/antinvestor/settingz/protocolbuffers/go/settings/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/cache"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/pkg/settingsclient"
	"github.com/antinvestor/service-payments/pkg/settingsclient/settingstest"
)

// refusingSettings refuses every read, as settings does for an account that
// holds no settings permission.
type refusingSettings struct {
	settingsv1connect.SettingsServiceClient
}

func (refusingSettings) ResolveSecret(
	context.Context, *settingsv1.ResolveSecretRequest,
) (*settingsv1.ResolveSecretResponse, error) {
	return nil, connect.NewError(connect.CodePermissionDenied, "denied")
}

func (refusingSettings) Get(context.Context, *settingsv1.GetRequest) (*settingsv1.GetResponse, error) {
	return nil, connect.NewError(connect.CodePermissionDenied, "denied")
}

// A partition's methods are read from its own setting; without one, or when
// settings cannot be read, CHECKOUT_PARTITION_METHODS applies.
func TestPartitionMethods_ReadsThePartitionsSetting(t *testing.T) {
	registry, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)
	env := business.PartitionAllowlists{"p1": {"pawapay"}, "*": {"none"}}
	own := settingsclient.Partition{TenantID: "t1", PartitionID: "p1"}
	other := settingsclient.Partition{TenantID: "t2", PartitionID: "p2"}
	value := func(v string) map[string]string { return map[string]string{"checkout": v} }

	settingstest.Modes(func(mode string, scoped bool) {
		t.Run(mode+": the partition's own setting", func(t *testing.T) {
			settings := &settingstest.Fake{Scoped: scoped, Values: map[settingsclient.Partition]map[string]string{
				own: value(`{"methods":["card"]}`),
			}}
			methods := business.NewPartitionMethods(settings, registry, env)
			require.Equal(t, []string{"card"}, methods.Allowlist(t.Context(), own.TenantID, own.PartitionID))
			require.Equal(t, []settingsclient.Partition{own}, settings.Named)
		})
		t.Run(mode+": no setting anywhere", func(t *testing.T) {
			settings := &settingstest.Fake{Scoped: scoped}
			methods := business.NewPartitionMethods(settings, registry, env)
			require.Equal(t, []string{"pawapay"}, methods.Allowlist(t.Context(), own.TenantID, own.PartitionID))
			require.Equal(t, []string{"none"}, methods.Allowlist(t.Context(), other.TenantID, other.PartitionID))
		})
		t.Run(mode+": a partition without its tenant is not looked up", func(t *testing.T) {
			settings := &settingstest.Fake{Scoped: scoped}
			methods := business.NewPartitionMethods(settings, registry, env)
			require.Equal(t, []string{"pawapay"}, methods.Allowlist(t.Context(), "", own.PartitionID))
			require.Empty(t, settings.Named)
		})
	})
	t.Run("another partition's setting does not apply", func(t *testing.T) {
		settings := &settingstest.Fake{Scoped: true, Values: map[settingsclient.Partition]map[string]string{
			other: value(`{"methods":["card"]}`),
		}}
		methods := business.NewPartitionMethods(settings, registry, env)
		require.Equal(t, []string{"pawapay"}, methods.Allowlist(t.Context(), own.TenantID, own.PartitionID))
	})
	t.Run("settings not granted", func(t *testing.T) {
		methods := business.NewPartitionMethods(refusingSettings{}, registry, env)
		require.Equal(t, []string{"pawapay"}, methods.Allowlist(t.Context(), own.TenantID, own.PartitionID))
	})
	t.Run("settings not configured", func(t *testing.T) {
		methods := business.NewPartitionMethods(nil, registry, env)
		require.Equal(t, []string{"pawapay"}, methods.Allowlist(t.Context(), own.TenantID, own.PartitionID))
	})
}

// countingRefusal refuses every read and counts them.
type countingRefusal struct {
	refusingSettings
	reads atomic.Int32
}

func (c *countingRefusal) Get(ctx context.Context, req *settingsv1.GetRequest) (*settingsv1.GetResponse, error) {
	c.reads.Add(1)
	return c.refusingSettings.Get(ctx, req)
}

// An unreadable setting is not read again on every page: its fallback is
// kept for a short while, per partition.
func TestPartitionMethods_UnreadableSettingIsNotReadOnEveryPage(t *testing.T) {
	registry, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)
	env := business.PartitionAllowlists{"p1": {"pawapay"}, "*": {"none"}}

	settings := &countingRefusal{}
	methods := business.NewPartitionMethods(settings, registry, env).
		WithCache(cache.NewInMemoryCache(), time.Minute)

	for range 5 {
		require.Equal(t, []string{"pawapay"}, methods.Allowlist(t.Context(), "t1", "p1"))
	}
	require.Equal(t, int32(1), settings.reads.Load(), "one read for the partition while its fallback is kept")

	require.Equal(t, []string{"none"}, methods.Allowlist(t.Context(), "t2", "p2"))
	require.Equal(t, int32(2), settings.reads.Load(), "another partition is read on its own")
}

// Without a cache every page still reads the setting (nothing to keep it in).
func TestPartitionMethods_UnreadableSettingWithoutCache(t *testing.T) {
	registry, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)
	settings := &countingRefusal{}
	methods := business.NewPartitionMethods(settings, registry, business.PartitionAllowlists{"*": {"pawapay"}})
	for range 3 {
		require.Equal(t, []string{"pawapay"}, methods.Allowlist(t.Context(), "t1", "p1"))
	}
	require.Equal(t, int32(3), settings.reads.Load())
}

// A read that fails because the payer's request ended must not keep the
// fallback: the next payer reads the setting again.
func TestPartitionMethods_CancelledReadIsNotKept(t *testing.T) {
	registry, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)
	settings := &countingRefusal{}
	methods := business.NewPartitionMethods(settings, registry, business.PartitionAllowlists{"*": {"pawapay"}}).
		WithCache(cache.NewInMemoryCache(), time.Minute)

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	require.Equal(t, []string{"pawapay"}, methods.Allowlist(cancelled, "t1", "p1"))
	require.Equal(t, []string{"pawapay"}, methods.Allowlist(t.Context(), "t1", "p1"))
	require.Equal(t, int32(2), settings.reads.Load(), "the cancelled read left the cache empty")
}
