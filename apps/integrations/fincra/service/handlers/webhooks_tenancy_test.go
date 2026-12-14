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

package handlers_test

import (
	"context"
	"net/http"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	settingsv1 "buf.build/gen/go/antinvestor/settingz/protocolbuffers/go/settings/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/fincratest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

const (
	tenantA    = "d7gi6lkpf2t67dlsqre0"
	partitionA = "d7gi6lkpf2t67dlsqreg"
	tenantB    = "d7gi6lkpf2t67dlsqrh0"
	partitionB = "d7gi6lkpf2t67dlsqrhg"
)

// tenancyCheckout is a successful hosted checkout of partitionA.
func (h *harness) tenancyCheckout() {
	h.srv.PutCheckout(&client.CheckoutPayment{
		ID: "1093511", Amount: 10, AmountExpected: 10, AmountReceived: 10, Currency: "USD",
		Reference: "fcr-p-tenancy01", MerchantReference: "prompt-t1", Status: "success",
		Metadata: map[string]any{"prompt_id": "prompt-t1", "tenant_id": tenantA, "partition_id": partitionA},
	})
}

const tenancyWebhook = `{"event":"charge.successful","data":{"id":601228,"amount":10,"currency":"USD",` +
	`"status":"success","reference":"fcr-p-tenancy01","metadata":{"prompt_id":"prompt-t1"}}}`

func TestWebhookPathShapes(t *testing.T) {
	for _, target := range []string{
		"/webhook/fincra",
		"/webhook/fincra/" + tenantA,
		"/webhook/fincra/" + tenantA + "/" + partitionA,
	} {
		t.Run(target, func(t *testing.T) {
			h := newHarness(t)
			h.tenancyCheckout()

			rr := h.post(t, target, tenancyWebhook, signed(tenancyWebhook))

			require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
			require.NotNil(t, h.payment.statusReq)
			assert.Equal(t, "prompt-t1", h.payment.statusReq.GetId())
			assert.Equal(t, commonv1.STATUS_SUCCESSFUL, h.payment.statusReq.GetStatus())
			require.NotNil(t, h.payment.claims)
			assert.Equal(t, tenantA, h.payment.claims.GetTenantID())
			assert.Equal(t, partitionA, h.payment.claims.GetPartitionID())
			require.NotNil(t, h.payment.named, "the tenancy travels to the payment service")
			assert.Equal(t, tenantA, h.payment.named.GetTenantID())
			assert.Equal(t, partitionA, h.payment.named.GetPartitionID())
		})
	}
}

func TestWebhookMintedURLNamesTheAccount(t *testing.T) {
	target := "/webhook/fincra/" + tenantA + "/" + partitionA
	tenantAccount := &tenancySettings{connections: map[string]string{
		credentials.TenancyConnectionName(tenantA, partitionA): boundConnection(tenantA, partitionA, "tenant-a-secret"),
	}}

	t.Run("account=default verifies with the service account although the tenancy has its own", func(t *testing.T) {
		h := newHarness(t)
		h.tenancyCheckout()
		rr := h.postWithSettings(t, tenantAccount, target+"?account=default", tenancyWebhook, signed(tenancyWebhook))
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		assert.Equal(t, partitionA, h.payment.claims.GetPartitionID(), "the path still narrows the record")
	})

	t.Run("account=default with another tenancy's record is refused", func(t *testing.T) {
		h := newHarness(t)
		h.tenancyCheckout()
		rr := h.postWithSettings(t, tenantAccount, "/webhook/fincra/"+tenantB+"/"+partitionB+"?account=default",
			tenancyWebhook, signed(tenancyWebhook))
		assert.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
		assert.Nil(t, h.payment.statusReq)
	})

	for _, query := range []string{"?account=tenant", "?account=default&connection=acme"} {
		t.Run("refused: "+query, func(t *testing.T) {
			h := newHarness(t)
			h.tenancyCheckout()
			rr := h.postWithSettings(t, tenantAccount, target+query, tenancyWebhook, signed(tenancyWebhook))
			assert.Equal(t, http.StatusNotFound, rr.Code, rr.Body.String())
			assert.Nil(t, h.payment.statusReq)
		})
	}
}

func TestWebhookPathTenancyMismatchIsRefused(t *testing.T) {
	for _, target := range []string{
		"/webhook/fincra/" + tenantB,
		"/webhook/fincra/" + tenantB + "/" + partitionB,
		"/webhook/fincra/" + tenantA + "/" + partitionB,
	} {
		t.Run(target, func(t *testing.T) {
			h := newHarness(t)
			h.tenancyCheckout()

			rr := h.post(t, target, tenancyWebhook, signed(tenancyWebhook))

			assert.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
			assert.Nil(t, h.payment.statusReq, "a cross-tenant webhook records nothing")
		})
	}
}

func TestWebhookPathTenancyWithoutRecordTenancy(t *testing.T) {
	// A record without stored tenancy is recorded under the path tenancy;
	// the payment service, scoped to it, holds no record of another
	// tenancy and answers not found, which is refused 404.
	h := newHarness(t)
	h.srv.PutCheckout(&client.CheckoutPayment{
		Amount: 10, Currency: "USD", Reference: "fcr-p-tenancy01", MerchantReference: "prompt-t1", Status: "success",
	})
	h.payment.err = connect.NewError(connect.CodeNotFound, "no such prompt")

	rr := h.post(t, "/webhook/fincra/"+tenantB+"/"+partitionB, tenancyWebhook, signed(tenancyWebhook))

	assert.Equal(t, http.StatusNotFound, rr.Code, rr.Body.String())
	require.NotNil(t, h.payment.claims, "the lookup ran only within the path tenancy")
	assert.Equal(t, tenantB, h.payment.claims.GetTenantID())
	assert.Equal(t, partitionB, h.payment.claims.GetPartitionID())
}

func TestWebhookBadPathIsNotFound(t *testing.T) {
	for _, target := range []string{
		"/webhook/fincra/",
		"/webhook/fincra/short",
		"/webhook/fincra/D7GI6LKPF2T67DLSQRE0",
		"/webhook/fincra/d7gi6lkpf2t67dlsqrew",  // w is outside base32hex
		"/webhook/fincra/d7gi6lkpf2t67dlsqre0x", // 21 characters
		"/webhook/fincra/" + tenantA + "/" + partitionA + "/extra",
		"/webhook/fincra/" + tenantA + "/",
		"/webhook/fincra/" + tenantA + "?tenant_id=" + tenantB,
		"/webhook/fincra/" + tenantA + "/" + partitionA + "?partition_id=" + partitionB,
		"/webhook/fincrax",
		"/webhook/fincra?tenant_id=" + tenantA + "%2Fpartition:" + partitionA,
		"/webhook/fincra?tenant_id=t1&partition_id=p%3A1",
	} {
		t.Run(target, func(t *testing.T) {
			h := newHarness(t)
			h.tenancyCheckout()

			rr := h.post(t, target, tenancyWebhook, signed(tenancyWebhook))

			assert.Equal(t, http.StatusNotFound, rr.Code, rr.Body.String())
			assert.Nil(t, h.payment.statusReq)
		})
	}
}

func TestWebhookPathSignatureFailure(t *testing.T) {
	for _, signature := range []string{"", "00ff", client.WebhookSignature("wrong-secret", []byte(tenancyWebhook))} {
		h := newHarness(t)
		h.tenancyCheckout()

		rr := h.post(t, "/webhook/fincra/"+tenantA+"/"+partitionA, tenancyWebhook, signature)

		assert.Equal(t, http.StatusUnauthorized, rr.Code, rr.Body.String())
		assert.Nil(t, h.payment.statusReq)
	}
}

func TestWebhookRedeliveryIsIdempotent(t *testing.T) {
	h := newHarness(t)
	h.tenancyCheckout()
	target := "/webhook/fincra/" + tenantA + "/" + partitionA

	first := h.post(t, target, tenancyWebhook, signed(tenancyWebhook))
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	firstReq := h.payment.statusReq

	second := h.post(t, target, tenancyWebhook, signed(tenancyWebhook))
	require.Equal(t, http.StatusOK, second.Code, second.Body.String())

	// The same verified outcome is recorded again under the same id and
	// external id; the payment service's status update is keyed by them.
	assert.True(t, proto.Equal(firstReq, h.payment.statusReq), "redelivery records the identical update")
}

// tenancySettings answers connections by name and not found otherwise, as
// the settings service does.
type tenancySettings struct {
	settingsv1connect.SettingsServiceClient
	connections map[string]string
	err         error
}

func (f *tenancySettings) Get(_ context.Context, req *settingsv1.GetRequest) (*settingsv1.GetResponse, error) {
	if f.err != nil {
		return nil, f.err
	}
	v, ok := f.connections[req.GetKey().GetName()]
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, "setting not found")
	}
	return &settingsv1.GetResponse{Data: &settingsv1.SettingObject{Value: v}}, nil
}

func boundConnection(tenantID, partitionID, secret string) string {
	return `{"X-FINCRA_SECRET_KEY":"` + fincratest.SecretKey + `","X-FINCRA_BUSINESS_ID":"` + fincratest.BusinessID +
		`","X-FINCRA_WEBHOOK_SECRET":"` + secret + `","X-FINCRA_TENANT_ID":"` + tenantID +
		`","X-FINCRA_PARTITION_ID":"` + partitionID + `"}`
}

func TestWebhookPathSelectsTenancyAccount(t *testing.T) {
	tenantSigned := client.WebhookSignature("tenant-a-secret", []byte(tenancyWebhook))
	target := "/webhook/fincra/" + tenantA + "/" + partitionA

	t.Run("the partition's own account verifies its webhooks", func(t *testing.T) {
		h := newHarness(t)
		h.tenancyCheckout()
		settings := &tenancySettings{connections: map[string]string{
			credentials.TenancyConnectionName(tenantA, partitionA): boundConnection(tenantA, partitionA, "tenant-a-secret"),
		}}

		rr := h.postWithSettings(t, settings, target, tenancyWebhook, tenantSigned)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		assert.Equal(t, tenantA, h.payment.claims.GetTenantID())
		assert.Equal(t, partitionA, h.payment.claims.GetPartitionID())

		h.payment.statusReq = nil
		rr = h.postWithSettings(t, settings, target, tenancyWebhook, signed(tenancyWebhook))
		assert.Equal(t, http.StatusUnauthorized, rr.Code, "the service's secret does not verify a tenancy account")
		assert.Nil(t, h.payment.statusReq)
	})

	t.Run("the tenant's account serves a partition without its own", func(t *testing.T) {
		h := newHarness(t)
		h.tenancyCheckout()
		settings := &tenancySettings{connections: map[string]string{
			credentials.TenancyConnectionName(tenantA, ""): boundConnection(tenantA, "", "tenant-a-secret"),
		}}

		rr := h.postWithSettings(t, settings, target, tenancyWebhook, tenantSigned)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		assert.Equal(t, partitionA, h.payment.claims.GetPartitionID())
	})

	t.Run("no tenancy account falls back to the service's account", func(t *testing.T) {
		h := newHarness(t)
		h.tenancyCheckout()

		rr := h.postWithSettings(t, &tenancySettings{}, target, tenancyWebhook, signed(tenancyWebhook))
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	})

	t.Run("an account bound to another tenancy is refused", func(t *testing.T) {
		h := newHarness(t)
		h.tenancyCheckout()
		settings := &tenancySettings{connections: map[string]string{
			credentials.TenancyConnectionName(tenantA, partitionA): boundConnection(tenantB, partitionB, "tenant-a-secret"),
		}}

		rr := h.postWithSettings(t, settings, target, tenancyWebhook, tenantSigned)
		assert.Equal(t, http.StatusServiceUnavailable, rr.Code, rr.Body.String())
		assert.Nil(t, h.payment.statusReq)
	})

	t.Run("a settings outage fails closed", func(t *testing.T) {
		h := newHarness(t)
		h.tenancyCheckout()
		settings := &tenancySettings{err: connect.NewError(connect.CodeUnavailable, "down")}

		rr := h.postWithSettings(t, settings, target, tenancyWebhook, signed(tenancyWebhook))
		assert.Equal(t, http.StatusServiceUnavailable, rr.Code, rr.Body.String())
		assert.Nil(t, h.payment.statusReq)
	})
}

func TestWebhookIncompleteTenancyIsRefused(t *testing.T) {
	t.Run("a record and URL naming only a tenant", func(t *testing.T) {
		h := newHarness(t)
		h.srv.PutCheckout(&client.CheckoutPayment{
			Amount: 10, Currency: "USD", Reference: "fcr-p-tenancy01", MerchantReference: "prompt-t1", Status: "success",
			Metadata: map[string]any{"prompt_id": "prompt-t1", "tenant_id": tenantA},
		})
		rr := h.post(t, "/webhook/fincra/"+tenantA, tenancyWebhook, signed(tenancyWebhook))
		assert.Equal(t, http.StatusUnprocessableEntity, rr.Code, rr.Body.String())
		assert.Nil(t, h.payment.statusReq, "a half tenancy would reach payment unscoped")
	})

	t.Run("a tenant-wide connection without a partition", func(t *testing.T) {
		h := newHarness(t)
		h.srv.PutCheckout(&client.CheckoutPayment{
			Amount: 10, Currency: "USD", Reference: "fcr-p-tenancy01", MerchantReference: "prompt-t1", Status: "success",
		})
		settings := &tenancySettings{connections: map[string]string{
			credentials.TenancyConnectionName(tenantA, ""): boundConnection(tenantA, "", "tenant-a-secret"),
		}}
		rr := h.postWithSettings(t, settings, "/webhook/fincra/"+tenantA, tenancyWebhook,
			client.WebhookSignature("tenant-a-secret", []byte(tenancyWebhook)))
		assert.Equal(t, http.StatusUnprocessableEntity, rr.Code, rr.Body.String())
		assert.Nil(t, h.payment.statusReq)
	})
}
