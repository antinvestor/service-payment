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
	"testing"

	"github.com/pitabwire/frame/v3/data"
	"github.com/stretchr/testify/assert"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
)

func TestPaymentPaths(t *testing.T) {
	momo := business.Method{Key: "mobile_money", Route: "pawapay", MethodType: "mobile_money"}
	card := business.Method{Key: "card", Route: "fincra", MethodType: "card", Redirect: true}
	usd := map[string]any{"method_type": "card", "label": "Card in USD", "url": "https://p.example/usd"}
	momoAlt := map[string]any{"method_type": "mobile_money", "label": "M-PESA", "url": "https://p.example/kes"}
	bad := map[string]any{"method_type": "card", "url": "javascript:alert(1)"}

	tests := []struct {
		name      string
		session   *models.CheckoutSession
		offered   []business.Method
		wantPaths []string
	}{
		{name: "card offered here: no path needed",
			session: &models.CheckoutSession{Ref: "r1", ReturnURL: "https://p.example/back"},
			offered: []business.Method{momo, card}},
		{name: "the product's card alternative when no card here",
			session: &models.CheckoutSession{Ref: "r2", ReturnURL: "https://p.example/back",
				Alternatives: data.JSONMap{"items": []any{usd}}},
			offered: []business.Method{momo}, wantPaths: []string{"https://p.example/usd"}},
		{name: "an alternative of a class offered here is not shown",
			session: &models.CheckoutSession{Ref: "r3", Alternatives: data.JSONMap{"items": []any{momoAlt, usd}}},
			offered: []business.Method{momo}, wantPaths: []string{"https://p.example/usd"}},
		{name: "hand-back to the cancel URL with the class and the session",
			session: &models.CheckoutSession{Ref: "r4", CancelURL: "https://p.example/cancel?x=1",
				ReturnURL: "https://p.example/back"},
			offered:   []business.Method{momo},
			wantPaths: []string{"https://p.example/cancel?checkout_alternative=card&checkout_ref=r4&x=1"}},
		{name: "hand-back to the return URL", session: &models.CheckoutSession{Ref: "r5", ReturnURL: "https://p.example/back"},
			wantPaths: []string{"https://p.example/back?checkout_alternative=card&checkout_ref=r5"}},
		{name: "unsafe alternatives are dropped",
			session: &models.CheckoutSession{Ref: "r6", Alternatives: data.JSONMap{"items": []any{bad}}},
			offered: []business.Method{momo}},
		{name: "no URL to hand back to", session: &models.CheckoutSession{Ref: "r7"}, offered: []business.Method{momo}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, p := range business.PaymentPaths(tt.session, tt.offered) {
				got = append(got, p.URL)
			}
			assert.Equal(t, tt.wantPaths, got)
		})
	}
}
