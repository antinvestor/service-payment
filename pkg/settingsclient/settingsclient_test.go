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

package settingsclient_test

import (
	"context"
	"errors"
	"testing"

	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	settingsv1 "buf.build/gen/go/antinvestor/settingz/protocolbuffers/go/settings/v1"
	"connectrpc.com/connect/v2"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/pkg/settingsclient"
)

// fakeSettings stands in for the settings service: ResolveSecret answers
// with resolveErr or resolveValue, Get with getValue.
type fakeSettings struct {
	settingsv1connect.SettingsServiceClient

	resolveValue string
	resolveErr   error
	getValue     string
	getErr       error

	resolveKeys []*settingsv1.Setting
	getCalls    int
}

func (f *fakeSettings) ResolveSecret(
	_ context.Context,
	req *settingsv1.ResolveSecretRequest,
) (*settingsv1.ResolveSecretResponse, error) {
	f.resolveKeys = append(f.resolveKeys, req.GetKey())
	if f.resolveErr != nil {
		return nil, f.resolveErr
	}
	return &settingsv1.ResolveSecretResponse{
		Data: &settingsv1.SettingObject{Id: "s1", Key: req.GetKey(), Value: f.resolveValue, Secret: true},
	}, nil
}

func (f *fakeSettings) Get(_ context.Context, req *settingsv1.GetRequest) (*settingsv1.GetResponse, error) {
	f.getCalls++
	if f.getErr != nil {
		return nil, f.getErr
	}
	return &settingsv1.GetResponse{Data: &settingsv1.SettingObject{Key: req.GetKey(), Value: f.getValue}}, nil
}

func key() *settingsv1.Setting {
	return &settingsv1.Setting{Name: "tenant:t1", Object: "Fincra", ObjectId: "Default", Module: "Fincra"}
}

func TestGet_ReadsThroughResolveSecret(t *testing.T) {
	fake := &fakeSettings{resolveValue: `{"X-FINCRA_SECRET_KEY":"sk"}`, getValue: "must not be used"}
	cli := settingsclient.ResolvingSecrets(fake)

	resp, err := cli.Get(t.Context(), &settingsv1.GetRequest{Key: key()})
	require.NoError(t, err)
	require.JSONEq(t, `{"X-FINCRA_SECRET_KEY":"sk"}`, resp.GetData().GetValue())
	require.Zero(t, fake.getCalls, "Get is not called when ResolveSecret answers")
	require.Len(t, fake.resolveKeys, 1)
	require.Equal(t, "tenant:t1", fake.resolveKeys[0].GetName(), "the key is passed through unchanged")
}

func TestGet_FallsBackOrMapsResolveErrors(t *testing.T) {
	cases := []struct {
		name         string
		resolveErr   error
		wantValue    string
		wantGetCalls int
		wantCode     connect.Code
	}{
		{
			name:       "missing setting reads as empty, like Get",
			resolveErr: connect.NewError(connect.CodeNotFound, "setting not found"),
			wantValue:  "",
		},
		{
			name:         "settings without ResolveSecret falls back to Get",
			resolveErr:   connect.NewError(connect.CodeUnimplemented, "unknown procedure"),
			wantValue:    "legacy",
			wantGetCalls: 1,
		},
		{
			name:         "account not granted setting_secret_read falls back to Get",
			resolveErr:   connect.NewError(connect.CodePermissionDenied, "denied"),
			wantValue:    "legacy",
			wantGetCalls: 1,
		},
		{
			name:       "other errors fail closed",
			resolveErr: connect.NewError(connect.CodeUnavailable, "down"),
			wantCode:   connect.CodeUnavailable,
		},
		{
			name:       "non-connect errors fail closed",
			resolveErr: errors.New("boom"),
			wantCode:   connect.CodeUnknown,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeSettings{resolveErr: tc.resolveErr, getValue: "legacy"}
			resp, err := settingsclient.ResolvingSecrets(fake).Get(t.Context(), &settingsv1.GetRequest{Key: key()})
			require.Equal(t, tc.wantGetCalls, fake.getCalls)
			if tc.wantCode != 0 {
				require.Error(t, err)
				require.Equal(t, tc.wantCode, connect.CodeOf(err))
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantValue, resp.GetData().GetValue())
		})
	}
}

func TestResolvingSecrets_NilClientStaysNil(t *testing.T) {
	require.Nil(t, settingsclient.ResolvingSecrets(nil))
}
