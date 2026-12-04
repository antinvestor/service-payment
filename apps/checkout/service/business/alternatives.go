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

package business

import (
	"errors"
	"net/url"
	"strings"

	"github.com/pitabwire/frame/v3/data"

	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// maxAlternatives bounds a session's product alternatives.
const maxAlternatives = 5

// Alternative is another way the product takes a session's payment, on its
// own page: card in USD for a KES session, for example. The hosted page
// links to it when the session's own methods cannot take that instrument.
type Alternative struct {
	MethodType string `json:"method_type"`
	Label      string `json:"label"`
	URL        string `json:"url"`
}

// HandBackParam is the query parameter checkout adds to the product's
// return or cancel URL when it hands the payer back to pay another way
// (its value is the instrument class, e.g. "card"); CheckoutRefParam names
// the session that was not paid.
const (
	HandBackParam    = "checkout_alternative"
	CheckoutRefParam = "checkout_ref"
)

func validateAlternatives(in []Alternative) error {
	if len(in) > maxAlternatives {
		return errors.New("at most 5 alternatives")
	}
	for _, a := range in {
		if strings.TrimSpace(a.MethodType) == "" {
			return errors.New("every alternative needs a method_type")
		}
		if !IsSafeReturnURL(a.URL) {
			return errors.New("alternative url must be an absolute http or https URL")
		}
	}
	return nil
}

func alternativesColumn(in []Alternative) data.JSONMap {
	if len(in) == 0 {
		return nil
	}
	items := make([]any, 0, len(in))
	for _, a := range in {
		items = append(items, map[string]any{
			"method_type": strings.ToLower(strings.TrimSpace(a.MethodType)),
			"label":       strings.TrimSpace(a.Label),
			"url":         strings.TrimSpace(a.URL),
		})
	}
	return data.JSONMap{"items": items}
}

// SessionAlternatives reads the product's alternatives stored on a session.
func SessionAlternatives(session *models.CheckoutSession) []Alternative {
	if session == nil || session.Alternatives == nil {
		return nil
	}
	raw, _ := session.Alternatives["items"].([]any)
	out := make([]Alternative, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		a := Alternative{}
		a.MethodType, _ = m["method_type"].(string)
		a.Label, _ = m["label"].(string)
		a.URL, _ = m["url"].(string)
		if a.MethodType != "" && IsSafeReturnURL(a.URL) {
			out = append(out, a)
		}
	}
	return out
}

// PaymentPaths are the ways off this page a payer is shown beside the
// session's methods, so every session has a card path:
//
//   - each product alternative whose instrument class no offered method
//     takes (card in USD on a KES session);
//   - when no offered method and no alternative takes a card, a hand-back to
//     the product (its cancel, else return, URL with checkout_alternative=card
//     and checkout_ref) so it can open a card payment in a currency that has one.
func PaymentPaths(session *models.CheckoutSession, offered []Method) []Alternative {
	types := map[string]bool{}
	for _, m := range offered {
		types[m.ResolvedMethodType()] = true
	}
	var paths []Alternative
	for _, a := range SessionAlternatives(session) {
		if !types[a.MethodType] {
			paths = append(paths, a)
			types[a.MethodType] = true
		}
	}
	if types[collection.PaymentMethodTypeCard] {
		return paths
	}
	if back := handBackURL(session, collection.PaymentMethodTypeCard); back != "" {
		paths = append(paths, Alternative{MethodType: collection.PaymentMethodTypeCard, URL: back})
	}
	return paths
}

// handBackURL is the product URL that takes the payer back to pay with
// methodType, or "" when the session names none.
func handBackURL(session *models.CheckoutSession, methodType string) string {
	if session == nil {
		return ""
	}
	base := session.CancelURL
	if strings.TrimSpace(base) == "" {
		base = session.ReturnURL
	}
	if !IsSafeReturnURL(base) {
		return ""
	}
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	q := u.Query()
	q.Set(HandBackParam, methodType)
	q.Set(CheckoutRefParam, session.Ref)
	u.RawQuery = q.Encode()
	return u.String()
}
