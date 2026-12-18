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

// Package settingstest stands in for the settings service in tests of code that
// reads partitions' settings.
package settingstest

import (
	"context"

	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	settingsv1 "buf.build/gen/go/antinvestor/settingz/protocolbuffers/go/settings/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/util"

	"github.com/antinvestor/service-payments/pkg/settingsclient"
)

// Fake is a settings service holding each partition's settings by name.
type Fake struct {
	settingsv1connect.SettingsServiceClient

	// Values maps a partition to its settings (name -> value).
	Values map[settingsclient.Partition]map[string]string
	// Scoped answers only from the partition a request names. Unscoped, a
	// setting of any partition answers, as settings services did before
	// lookups were scoped.
	Scoped bool
	// Named lists the partition each request named, in order; the zero
	// Partition when it named none.
	Named []settingsclient.Partition
}

// Modes runs test against a settings service of either kind.
func Modes(run func(name string, scoped bool)) {
	run("unscoped settings", false)
	run("scoped settings", true)
}

func (f *Fake) find(ctx context.Context, name string) (string, bool) {
	var named settingsclient.Partition
	if tenancy := util.GetTenancy(ctx); tenancy != nil {
		named = settingsclient.Partition{TenantID: tenancy.GetTenantID(), PartitionID: tenancy.GetPartitionID()}
	}
	f.Named = append(f.Named, named)
	for owner, values := range f.Values {
		if value, ok := values[name]; ok && (!f.Scoped || owner == named) {
			return value, true
		}
	}
	return "", false
}

// ResolveSecret implements the settings client.
func (f *Fake) ResolveSecret(
	ctx context.Context, req *settingsv1.ResolveSecretRequest,
) (*settingsv1.ResolveSecretResponse, error) {
	value, ok := f.find(ctx, req.GetKey().GetName())
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, "setting not found")
	}
	return &settingsv1.ResolveSecretResponse{
		Data: &settingsv1.SettingObject{Id: "s1", Key: req.GetKey(), Value: value},
	}, nil
}

// Get implements the settings client.
func (f *Fake) Get(ctx context.Context, req *settingsv1.GetRequest) (*settingsv1.GetResponse, error) {
	value, _ := f.find(ctx, req.GetKey().GetName())
	return &settingsv1.GetResponse{Data: &settingsv1.SettingObject{Key: req.GetKey(), Value: value}}, nil
}
