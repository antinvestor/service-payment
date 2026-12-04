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

package queue_test

import (
	"net/http"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/config"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/pawapaytest"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/queue"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

func fakeResolver(fake *pawapaytest.Server) *credentials.Resolver {
	return credentials.NewResolver(nil, &config.PawapayConfig{
		APIToken: pawapaytest.APIToken, Environment: "sandbox", BaseURL: fake.URL,
	})
}

type promptSpec struct {
	source    string // what the payment service put on the source (the number)
	recipient string
	currency  string
	units     int64
	nanos     int32
	provider  string // extra "provider"
}

func (p promptSpec) payload(t *testing.T, id string) []byte {
	t.Helper()
	req := &paymentv1.InitiatePromptRequest{
		Id:        id,
		Source:    &commonv1.ContactLink{ProfileId: "profile-1", ContactId: p.source},
		Recipient: &commonv1.ContactLink{ProfileId: "profile-1", ContactId: p.recipient},
		Amount:    &commonv1.Money{CurrencyCode: p.currency, Units: p.units, Nanos: p.nanos},
	}
	if p.provider != "" {
		req.Extra, _ = structpb.NewStruct(map[string]any{"provider": p.provider})
	}
	raw, err := proto.Marshal(req)
	require.NoError(t, err)
	return raw
}

// TestPromptWorkerRoutesEachPayerToTheirOperator runs the deposit worker
// against the pawaPay fake for payers in several countries: the operator
// comes from the payer's number, is checked against the account's active
// configuration for the prompt's currency and amount, and nothing is fixed
// per deployment.
//
//nolint:funlen // table of countries and refusals
func TestPromptWorkerRoutesEachPayerToTheirOperator(t *testing.T) {
	tests := []struct {
		name         string
		prompt       promptSpec
		wantProvider string
		wantPhone    string
		wantAmount   string
		wantFailCode string
		wantNetwork  string
		wantFallback string
	}{
		{
			name:         "Kenyan M-Pesa number in KES",
			prompt:       promptSpec{source: "+254 712 345 678", recipient: "contact-1", currency: "KES", units: 1300},
			wantProvider: "MPESA_KEN", wantPhone: "254712345678", wantAmount: "1300", wantNetwork: "M-PESA",
		},
		{
			name:         "Ghana MTN number in GHS with pesewas",
			prompt:       promptSpec{source: "233241234567", currency: "GHS", units: 150, nanos: 500_000_000},
			wantProvider: "MTN_MOMO_GHA", wantPhone: "233241234567", wantAmount: "150.5", wantNetwork: "MTN MoMo",
			wantFallback: "Dial *170# on your phone. Choose My Wallet, then My Approvals",
		},
		{
			name:         "Ghana Vodafone number in GHS",
			prompt:       promptSpec{source: "233201234567", currency: "GHS", units: 150},
			wantProvider: "VODAFONE_GHA", wantPhone: "233201234567", wantAmount: "150", wantNetwork: "Telecel Cash",
		},
		{
			name:         "Uganda Airtel number in whole UGX",
			prompt:       promptSpec{source: "256701234567", currency: "UGX", units: 37000},
			wantProvider: "AIRTEL_OAPI_UGA", wantPhone: "256701234567", wantAmount: "37000", wantNetwork: "Airtel Money",
		},
		{
			name: "number on the recipient when the source holds a contact id",
			prompt: promptSpec{source: "contact-abc", recipient: "254712345678", currency: "KES",
				units: 1300},
			wantProvider: "MPESA_KEN", wantPhone: "254712345678", wantAmount: "1300",
		},
		{
			name:         "a method key in extra provider is ignored",
			prompt:       promptSpec{source: "254712345678", currency: "KES", units: 1300, provider: "pawapay"},
			wantProvider: "MPESA_KEN", wantPhone: "254712345678", wantAmount: "1300",
		},
		{
			name: "an operator the payer chose overrides the prediction (ported number)",
			prompt: promptSpec{source: "233241234567", currency: "GHS", units: 150,
				provider: "VODAFONE_GHA"},
			wantProvider: "VODAFONE_GHA", wantPhone: "233241234567", wantAmount: "150",
		},
		{
			name:         "a country the account is not active in fails",
			prompt:       promptSpec{source: "2348031234567", currency: "NGN", units: 15000},
			wantFailCode: "unsupported_network",
		},
		{
			name:         "a currency the operator does not take fails",
			prompt:       promptSpec{source: "254712345678", currency: "USD", units: 10},
			wantFailCode: "unsupported_network",
		},
		{
			name:         "decimals on a whole-units operator fail instead of rounding",
			prompt:       promptSpec{source: "254712345678", currency: "KES", units: 1300, nanos: 500_000_000},
			wantFailCode: "amount_precision",
		},
		{
			name:         "an amount below the operator minimum fails",
			prompt:       promptSpec{source: "256771234567", currency: "UGX", units: 100},
			wantFailCode: "amount_out_of_range",
		},
		{
			name:         "sub-cent amounts are never rounded",
			prompt:       promptSpec{source: "233241234567", currency: "GHS", units: 150, nanos: 4_000_000},
			wantFailCode: "amount_precision",
		},
		{
			name:         "a number pawaPay cannot read fails",
			prompt:       promptSpec{source: "999", currency: "KES", units: 1300},
			wantFailCode: "invalid_number",
		},
		{
			name:         "no number at all fails",
			prompt:       promptSpec{source: "contact-abc", currency: "KES", units: 1300},
			wantFailCode: "invalid_number",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := pawapaytest.New(t)
			ev := &fakeEvents{}
			h := queue.NewPromptHandler(ev, client.NewClient(), fakeResolver(fake))

			err := h.Handle(t.Context(), map[string]string{"tenant_id": "t1", "partition_id": "p1"},
				tt.prompt.payload(t, "prompt-"+tt.name))

			require.NoError(t, err)
			require.Len(t, ev.emitted, 1)
			st := ev.emitted[0]
			extras := st.GetExtras().AsMap()
			if tt.wantFailCode != "" {
				assert.Equal(t, commonv1.STATUS_FAILED, st.GetStatus())
				assert.Equal(t, tt.wantFailCode, extras["failure_code"])
				assert.Zero(t, fake.DepositCount(), "nothing is sent to pawaPay")
				return
			}
			assert.Equal(t, commonv1.STATUS_IN_PROCESS, st.GetStatus())
			assert.Equal(t, tt.wantProvider, extras["network"])
			if tt.wantNetwork != "" {
				assert.Equal(t, tt.wantNetwork, extras[collection.ExtraNetworkName])
			}
			if tt.wantFallback != "" {
				assert.Equal(t, tt.wantFallback, extras[collection.ExtraPaymentFallback])
			} else {
				assert.NotContains(t, extras, collection.ExtraPaymentFallback)
			}
			req := fake.LastDepositRequest()
			require.NotNil(t, req)
			payer, _ := req["payer"].(map[string]any)
			details, _ := payer["accountDetails"].(map[string]any)
			assert.Equal(t, tt.wantProvider, details["provider"])
			assert.Equal(t, tt.wantPhone, details["phoneNumber"])
			assert.Equal(t, tt.wantAmount, req["amount"])
			assert.Equal(t, tt.prompt.currency, req["currency"])
		})
	}
}

// TestPromptWorkerRedeliveryPromptsOnce delivers one prompt three times,
// once after a lost response: pawaPay holds one deposit and the payer gets
// one PIN request.
func TestPromptWorkerRedeliveryPromptsOnce(t *testing.T) {
	fake := pawapaytest.New(t)
	fake.LoseResponse["POST /v2/deposits"] = []int{http.StatusBadGateway}
	ev := &fakeEvents{}
	h := queue.NewPromptHandler(ev, client.NewClient(), fakeResolver(fake))
	payload := promptSpec{source: "254712345678", currency: "KES", units: 1300}.payload(t, "prompt-redeliver")

	for range 3 {
		require.NoError(t, h.Handle(t.Context(), map[string]string{"tenant_id": "t1"}, payload))
	}

	assert.Equal(t, 1, fake.DepositCount(), "one deposit for the prompt")
	for _, req := range fake.DepositRequests {
		// The HTTP client may retry the lost answer; every attempt carries
		// the same deposit id, so pawaPay holds one deposit.
		assert.Equal(t, fake.DepositRequests[0]["depositId"], req["depositId"])
	}
	for _, st := range ev.emitted {
		assert.Equal(t, commonv1.STATUS_IN_PROCESS, st.GetStatus())
	}
}

// TestPromptWorkerUnknownOutcomeIsRetried: pawaPay answered 500 on
// predict-provider, so the prompt is redelivered rather than failed.
func TestPromptWorkerUnknownOutcomeIsRetried(t *testing.T) {
	fake := pawapaytest.New(t)
	fake.FailNext["POST /v2/predict-provider"] = []int{http.StatusInternalServerError}
	ev := &fakeEvents{}
	h := queue.NewPromptHandler(ev, client.NewClient(), fakeResolver(fake))

	err := h.Handle(t.Context(), nil, promptSpec{source: "254712345678", currency: "KES", units: 1300}.payload(t, "p"))

	require.Error(t, err)
	assert.Empty(t, ev.emitted)
	assert.Zero(t, fake.DepositCount())
}

// TestPromptWorkerReportsTheCollectedAmount: a redelivered prompt whose
// deposit pawaPay already completed reports pawaPay's amount, so the payment
// service posts what was collected (and flags any difference).
func TestPromptWorkerReportsTheCollectedAmount(t *testing.T) {
	tests := []struct {
		name       string
		collected  string
		wantStatus commonv1.STATUS
	}{
		{name: "the amount asked", collected: "1300", wantStatus: commonv1.STATUS_SUCCESSFUL},
		{name: "another amount is still a success", collected: "1250", wantStatus: commonv1.STATUS_SUCCESSFUL},
		{name: "nothing collected fails", collected: "0", wantStatus: commonv1.STATUS_FAILED},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := pawapaytest.New(t)
			ev := &fakeEvents{}
			h := queue.NewPromptHandler(ev, client.NewClient(), fakeResolver(fake))
			payload := promptSpec{source: "254712345678", currency: "KES", units: 1300}.payload(t, "prompt-amt")
			require.NoError(t, h.Handle(t.Context(), nil, payload))
			depositID, _ := fake.LastDepositRequest()["depositId"].(string)
			fake.CompleteDeposit(depositID, tt.collected)

			require.NoError(t, h.Handle(t.Context(), nil, payload))

			require.Len(t, ev.emitted, 2)
			final := ev.emitted[1]
			assert.Equal(t, tt.wantStatus, final.GetStatus())
			extras := final.GetExtras().AsMap()
			if tt.wantStatus == commonv1.STATUS_SUCCESSFUL {
				assert.Equal(t, tt.collected, extras["amount"])
				assert.Equal(t, "KES", extras["currency"])
			} else {
				assert.Equal(t, client.FailureNothingCollected, extras["failure_code"])
			}
		})
	}
}

// TestPromptWorkerTransientAnswersAreRetried: a rate limit or timeout from
// pawaPay redelivers the prompt; refused credentials fail it as such.
func TestPromptWorkerTransientAnswersAreRetried(t *testing.T) {
	tests := []struct {
		name         string
		status       int
		wantRetry    bool
		wantFailCode string
	}{
		{name: "rate limited", status: http.StatusTooManyRequests, wantRetry: true},
		{name: "request timeout", status: http.StatusRequestTimeout, wantRetry: true},
		{name: "token refused", status: http.StatusUnauthorized, wantFailCode: "credentials_error"},
		{name: "forbidden", status: http.StatusForbidden, wantFailCode: "credentials_error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := pawapaytest.New(t)
			fake.FailNext["POST /v2/predict-provider"] = []int{tt.status}
			ev := &fakeEvents{}
			h := queue.NewPromptHandler(ev, client.NewClient(), fakeResolver(fake))

			err := h.Handle(t.Context(), nil,
				promptSpec{source: "233241234567", currency: "GHS", units: 150}.payload(t, "p"))

			assert.Zero(t, fake.DepositCount())
			if tt.wantRetry {
				require.Error(t, err)
				assert.Empty(t, ev.emitted)
				return
			}
			require.NoError(t, err)
			require.Len(t, ev.emitted, 1)
			assert.Equal(t, commonv1.STATUS_FAILED, ev.emitted[0].GetStatus())
			assert.Equal(t, tt.wantFailCode, ev.emitted[0].GetExtras().AsMap()["failure_code"])
		})
	}
}

// TestWorkersUseOnlyAllowedEnabledMarkets: deposits and payouts go only to
// markets the account enables for that operation AND the owner allows.
//
//nolint:funlen // one table of markets
func TestWorkersUseOnlyAllowedEnabledMarkets(t *testing.T) {
	tests := []struct {
		name         string
		allowed      string
		environment  string
		payout       bool
		phone        string
		currency     string
		units        int64
		depositOnly  bool // the market enables deposits but not payouts
		wantFailCode string
	}{
		{name: "allowed and enabled", allowed: "UGA,GHA,NGA", environment: "production",
			phone: "256771234567", currency: "UGX", units: 37000},
		{name: "enabled but not allowed", allowed: "UGA", environment: "production",
			phone: "233241234567", currency: "GHS", units: 150, wantFailCode: "market_not_allowed"},
		{name: "another operator of an allowed country", allowed: "GHA:GHS:VODAFONE_GHA", environment: "production",
			phone: "233241234567", currency: "GHS", units: 150, wantFailCode: "market_not_allowed"},
		{name: "allowed but not enabled", allowed: "NGA", environment: "production",
			phone: "2348031234567", currency: "NGN", units: 15000, wantFailCode: "unsupported_network"},
		{name: "unset in production collects nowhere", environment: "production",
			phone: "256771234567", currency: "UGX", units: 37000, wantFailCode: "market_not_allowed"},
		{name: "unset in the sandbox uses what is enabled", environment: "sandbox",
			phone: "256771234567", currency: "UGX", units: 37000},
		{name: "a payout where only deposits are enabled", allowed: "UGA", environment: "production",
			payout: true, depositOnly: true, phone: "256771234567", currency: "UGX", units: 37000,
			wantFailCode: "unsupported_network"},
		{name: "a payout where payouts are enabled", allowed: "UGA", environment: "production",
			payout: true, phone: "256771234567", currency: "UGX", units: 37000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := pawapaytest.New(t)
			if tt.depositOnly {
				for i := range fake.Conf.Countries {
					for j := range fake.Conf.Countries[i].Providers {
						for k := range fake.Conf.Countries[i].Providers[j].Currencies {
							delete(fake.Conf.Countries[i].Providers[j].Currencies[k].OperationTypes, "PAYOUT")
						}
					}
				}
			}
			resolver := credentials.NewResolver(nil, &config.PawapayConfig{
				APIToken: pawapaytest.APIToken, Environment: tt.environment, BaseURL: fake.URL,
				AllowedMarkets: tt.allowed,
			})
			ev := &fakeEvents{}
			money := &commonv1.Money{CurrencyCode: tt.currency, Units: tt.units}
			var err error
			if tt.payout {
				raw, marshalErr := proto.Marshal(&paymentv1.Payment{
					Id: "payment-" + tt.name, Recipient: &commonv1.ContactLink{ContactId: tt.phone},
					Amount: money, Outbound: true,
				})
				require.NoError(t, marshalErr)
				err = queue.NewPaymentHandler(ev, client.NewClient(), resolver).Handle(t.Context(), nil, raw)
			} else {
				err = queue.NewPromptHandler(ev, client.NewClient(), resolver).Handle(t.Context(), nil,
					promptSpec{source: tt.phone, currency: tt.currency, units: tt.units}.payload(t, "p-"+tt.name))
			}

			require.NoError(t, err)
			require.Len(t, ev.emitted, 1)
			extras := ev.emitted[0].GetExtras().AsMap()
			if tt.wantFailCode != "" {
				assert.Equal(t, commonv1.STATUS_FAILED, ev.emitted[0].GetStatus())
				assert.Equal(t, tt.wantFailCode, extras["failure_code"])
				assert.Zero(t, fake.DepositCount(), "nothing is sent to pawaPay")
				return
			}
			assert.Equal(t, commonv1.STATUS_IN_PROCESS, ev.emitted[0].GetStatus())
		})
	}
}
