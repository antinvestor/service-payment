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

package queue

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/util/decimalx"
)

// pawaPay operation types in the active configuration.
const (
	operationDeposit = "DEPOSIT"
	operationPayout  = "PAYOUT"
)

// Reasons a payment cannot go through pawaPay for its payer; each is a
// permanent outcome (the prompt fails, the product falls back).
const (
	reasonInvalidNumber      = "invalid_number"
	reasonUnsupportedNetwork = "unsupported_network"
	reasonNetworkClosed      = "network_closed"
	reasonAmountPrecision    = "amount_precision"
	reasonAmountOutOfRange   = "amount_out_of_range"
	reasonMarketNotAllowed   = "market_not_allowed"
)

// routeError says why pawaPay cannot carry a payment for this payer.
type routeError struct {
	reason string
	msg    string
}

func (e *routeError) Error() string { return e.reason + ": " + e.msg }

// mmoRoute is the mobile money operator and amount a payment goes out on.
type mmoRoute struct {
	Provider string // pawaPay provider code, e.g. MPESA_KEN
	MSISDN   string // the payer's number as pawaPay sanitised it
	Country  string // ISO 3166-1 alpha-3
	Amount   string // amount in pawaPay's format for this provider
	// NetworkName is the operator's payer-facing name ("MTN MoMo").
	NetworkName string
	// Fallback is how the payer reaches or revives the PIN prompt when it
	// does not show (the operator's USSD steps), or "".
	Fallback string
}

// networks picks the operator of a payer's number and checks the account
// may use it, for the payment's currency and amount, against pawaPay's
// active configuration. Nothing is fixed per deployment: whichever
// countries and operators pawaPay has activated are served.
type networks struct {
	cli  client.PawapayClient
	conf *client.ConfigurationCache
}

func newNetworks(cli client.PawapayClient) *networks {
	return &networks{cli: cli, conf: client.NewConfigurationCache(cli)}
}

// route resolves the operator for phone and validates the money against it.
// Only what the account's active configuration enables for this operation
// (operator, currency, status, decimals, limits) and the owner's markets
// allow is used; pawaPay's general availability is never consulted.
// requested is an operator the payer or caller named (an extra "provider");
// it is used only when it is an operator the account has for the number's
// country, so method keys such as "pawapay" or "mobile_money" are ignored.
// Errors are *routeError (permanent), collection.Uncertain (retry), or
// another error from pawaPay (permanent).
func (n *networks) route(
	ctx context.Context,
	creds *client.Credentials,
	markets client.Markets,
	operation, phone, requested string,
	money *commonv1.Money,
) (*mmoRoute, error) {
	number := digitsOnly(phone)
	if number == "" {
		return nil, &routeError{reason: reasonInvalidNumber, msg: "no phone number to charge"}
	}

	prediction, err := n.cli.PredictProvider(ctx, creds, number)
	if err != nil {
		var apiErr *client.APIError
		if !collection.IsUncertain(err) && errors.As(err, &apiErr) &&
			(apiErr.Status == http.StatusBadRequest || apiErr.Status == http.StatusUnprocessableEntity) {
			return nil, &routeError{reason: reasonInvalidNumber, msg: err.Error()}
		}
		return nil, fmt.Errorf("predict provider: %w", err)
	}

	conf, err := n.conf.Get(ctx, creds, operation)
	if err != nil {
		return nil, err
	}

	country := findCountry(conf, prediction.Country)
	if country == nil {
		return nil, &routeError{reason: reasonUnsupportedNetwork,
			msg: fmt.Sprintf("country %s is not active on the pawaPay account", prediction.Country)}
	}
	provider := findProvider(country, requested)
	if provider == nil {
		provider = findProvider(country, prediction.Provider)
	}
	if provider == nil {
		return nil, &routeError{reason: reasonUnsupportedNetwork,
			msg: fmt.Sprintf("operator %s is not active on the pawaPay account", prediction.Provider)}
	}

	currency := strings.ToUpper(money.GetCurrencyCode())
	op, ok := operationFor(provider, currency, operation)
	if !ok {
		return nil, &routeError{reason: reasonUnsupportedNetwork,
			msg: fmt.Sprintf("%s takes no %s in %s", provider.Provider, strings.ToLower(operation), currency)}
	}
	if !markets.Allows(country.Country, currency, provider.Provider) {
		return nil, &routeError{reason: reasonMarketNotAllowed,
			msg: fmt.Sprintf("%s %s %s is not in PAWAPAY_ALLOWED_MARKETS", country.Country, currency, provider.Provider)}
	}
	if strings.EqualFold(op.Status, "CLOSED") {
		return nil, &routeError{reason: reasonNetworkClosed,
			msg: fmt.Sprintf("%s %s is closed", provider.Provider, strings.ToLower(operation))}
	}

	amount, err := providerAmount(money, op)
	if err != nil {
		return nil, err
	}
	return &mmoRoute{
		Provider:    provider.Provider,
		MSISDN:      firstNonEmpty(prediction.PhoneNumber, number),
		Country:     country.Country,
		Amount:      amount,
		NetworkName: networkName(provider),
		Fallback:    promptFallback(op),
	}, nil
}

func findCountry(conf *client.ActiveConfiguration, country string) *client.CountryConfig {
	for i := range conf.Countries {
		if strings.EqualFold(conf.Countries[i].Country, country) {
			return &conf.Countries[i]
		}
	}
	return nil
}

func findProvider(country *client.CountryConfig, code string) *client.ProviderConfig {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil
	}
	for i := range country.Providers {
		if strings.EqualFold(country.Providers[i].Provider, code) {
			return &country.Providers[i]
		}
	}
	return nil
}

func operationFor(provider *client.ProviderConfig, currency, operation string) (client.OperationConfig, bool) {
	for _, c := range provider.Currencies {
		if !strings.EqualFold(c.Currency, currency) {
			continue
		}
		op, ok := c.OperationTypes[operation]
		return op, ok
	}
	return client.OperationConfig{}, false
}

// providerAmount formats money for the operator and checks it against the
// operator's decimals and limits. A fractional amount is never rounded on
// an operator that takes whole units: the payer would pay another amount.
func providerAmount(money *commonv1.Money, op client.OperationConfig) (string, error) {
	if money.GetNanos()%nanosPerCent != 0 {
		return "", &routeError{reason: reasonAmountPrecision,
			msg: fmt.Sprintf("amount %d.%09d has more than two decimals", money.GetUnits(), money.GetNanos())}
	}
	amount := formatMoneyAmount(money)
	value, err := decimalx.NewFromString(amount)
	if err != nil || !value.IsPositive() {
		return "", &routeError{reason: reasonAmountOutOfRange, msg: fmt.Sprintf("amount %q", amount)}
	}
	if strings.EqualFold(op.DecimalsInAmount, "NONE") && strings.Contains(amount, ".") {
		return "", &routeError{reason: reasonAmountPrecision,
			msg: fmt.Sprintf("amount %s has decimals the operator does not take", amount)}
	}
	if minAmount, parseErr := decimalx.NewFromString(op.MinAmount); parseErr == nil && value.LessThan(minAmount) {
		return "", &routeError{reason: reasonAmountOutOfRange,
			msg: fmt.Sprintf("amount %s is below the minimum %s", amount, op.MinAmount)}
	}
	if maxAmount, parseErr := decimalx.NewFromString(op.MaxAmount); parseErr == nil && value.GreaterThan(maxAmount) {
		return "", &routeError{reason: reasonAmountOutOfRange,
			msg: fmt.Sprintf("amount %s is above the maximum %s", amount, op.MaxAmount)}
	}
	return amount, nil
}

// routeFailure maps a route error to the failure reason and extras reported.
func routeFailure(err error) (string, map[string]any) {
	var re *routeError
	if errors.As(err, &re) {
		return re.reason, map[string]any{"failure_code": re.reason, "failure_message": re.msg}
	}
	var apiErr *client.APIError
	if errors.As(err, &apiErr) && apiErr.Unauthorized() {
		return "credentials_error", map[string]any{"failure_code": "credentials_error", "error": err.Error()}
	}
	return "provider_error", map[string]any{"error": err.Error()}
}

func digitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// operatorFamilies name pawaPay operator codes the way payers know them;
// any other operator takes pawaPay's display name.
//
//nolint:gochecknoglobals // immutable lookup table.
var operatorFamilies = []struct{ prefix, name string }{
	{"MTN_MOMO_", "MTN MoMo"},
	{"AIRTEL_", "Airtel Money"},
	{"MPESA_", "M-PESA"},
	{"VODACOM_MPESA_", "M-PESA"},
	{"ORANGE_", "Orange Money"},
	{"MOOV_", "Moov Money"},
	{"WAVE_", "Wave"},
	{"ECOCASH_", "EcoCash"},
}

// networkName is the payer-facing name of a pawaPay operator.
func networkName(provider *client.ProviderConfig) string {
	code := strings.ToUpper(provider.Provider)
	for _, f := range operatorFamilies {
		if strings.HasPrefix(code, f.prefix) {
			return f.name
		}
	}
	return firstNonEmpty(provider.DisplayName, provider.Provider)
}

// promptFallback joins the operator's English steps to reach or revive the
// PIN prompt (USSD first), when pawaPay publishes them.
func promptFallback(op client.OperationConfig) string {
	if op.PinPromptInstructions == nil {
		return ""
	}
	for _, kind := range []string{"USSD", "APP"} {
		for _, ch := range op.PinPromptInstructions.Channels {
			if !strings.EqualFold(ch.Type, kind) {
				continue
			}
			if steps := ch.Steps("en"); len(steps) > 0 {
				return strings.Join(steps, ". ")
			}
		}
	}
	return ""
}
