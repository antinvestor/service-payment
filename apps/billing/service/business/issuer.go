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
	"context"
	"net/mail"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	tenancyv1 "buf.build/gen/go/antinvestor/tenancy/protocolbuffers/go/tenancy/v1"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
)

// Partition (tenancy) property keys an issuer's documents read. The
// branding_* and support_* keys are the ones the hosted checkout page and
// the sign-in pages read, so a partition is branded once everywhere.
const (
	PropBrandName         = "branding_name"
	PropBrandLogoURL      = "branding_logo_url"
	PropBrandPrimary      = "branding_primary_colour"
	PropSupportEmail      = "support_email"
	PropSupportURL        = "support_url"
	PropLegalName         = "legal_name"
	PropLegalAddress      = "legal_address"
	PropTaxID             = "tax_id"
	PropDocumentFooter    = "billing_document_footer"
	PropInvoicePrefix     = "billing_invoice_prefix"
	PropReceiptPrefix     = "billing_receipt_prefix"
	PropCreditNotePrefix  = "billing_credit_note_prefix"
	PropAllowPartPayments = "billing_allow_part_payments"
)

const (
	maxIssuerText    = 200
	maxIssuerAddress = 500
	maxIssuerFooter  = 1000
	maxIssuerURL     = 500
)

//nolint:gochecknoglobals // compiled once; immutable.
var (
	hexColourRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	prefixRe    = regexp.MustCompile(`^[A-Z0-9]{1,10}$`)
)

// Issuer is how an issuing partition appears on its documents. Every field
// is validated and length-bounded; templates escape it again on output.
type Issuer struct {
	PartitionID       string
	DisplayName       string
	LegalName         string
	Address           string
	TaxID             string
	LogoURL           string
	PrimaryColour     string
	SupportEmail      string
	SupportURL        string
	Footer            string
	InvoicePrefix     string
	ReceiptPrefix     string
	CreditNotePrefix  string
	AllowPartPayments bool
}

// Prefix is the number prefix of docType for this issuer.
func (i Issuer) Prefix(docType string) string {
	switch docType {
	case models.DocTypeInvoice:
		return orDefault(i.InvoicePrefix, docType)
	case models.DocTypeReceipt:
		return orDefault(i.ReceiptPrefix, docType)
	case models.DocTypeCreditNote:
		return orDefault(i.CreditNotePrefix, docType)
	default:
		return docType
	}
}

// Snapshot is what an issued document keeps of its issuer.
func (i Issuer) Snapshot() data.JSONMap {
	return data.JSONMap{
		"partition_id":  i.PartitionID,
		"display_name":  i.DisplayName,
		"legal_name":    i.LegalName,
		"address":       i.Address,
		"tax_id":        i.TaxID,
		"logo_url":      i.LogoURL,
		"primary":       i.PrimaryColour,
		"support_email": i.SupportEmail,
		"support_url":   i.SupportURL,
		"footer":        i.Footer,
	}
}

// IssuerSource resolves the issuer details of a partition.
type IssuerSource interface {
	Issuer(ctx context.Context, partitionID string) Issuer
}

// StaticIssuerSource gives every partition the same details (used when no
// tenancy service is configured, and in tests).
type StaticIssuerSource struct{ Default Issuer }

// Issuer returns the static details for partitionID.
func (s StaticIssuerSource) Issuer(_ context.Context, partitionID string) Issuer {
	out := s.Default
	out.PartitionID = partitionID
	return out
}

// PartitionGetter reads a partition from tenancy.
type PartitionGetter interface {
	GetPartition(ctx context.Context, partitionID string) (*tenancyv1.PartitionObject, error)
}

// TenancyIssuerSource reads issuer details from the partition's tenancy
// properties. A failed lookup falls back to the defaults (documents are
// still issued; their branding is plain).
type TenancyIssuerSource struct {
	Getter   PartitionGetter
	Defaults Issuer
}

// Issuer resolves the partition's issuer details.
func (s TenancyIssuerSource) Issuer(ctx context.Context, partitionID string) Issuer {
	out := s.Defaults
	out.PartitionID = partitionID
	if s.Getter == nil || strings.TrimSpace(partitionID) == "" {
		return out
	}
	partition, err := s.Getter.GetPartition(ctx, partitionID)
	if err != nil || partition == nil {
		util.Log(ctx).WithError(err).WithField("partition_id", partitionID).
			Warn("billing documents: partition lookup failed; issuing with default issuer details")
		return out
	}
	props := map[string]any{}
	if partition.GetProperties() != nil {
		props = partition.GetProperties().AsMap()
	}
	return IssuerFromProperties(partitionID, partition.GetName(), props, s.Defaults)
}

// IssuerFromProperties builds issuer details from partition properties,
// dropping any value that fails validation.
func IssuerFromProperties(partitionID, name string, props map[string]any, defaults Issuer) Issuer {
	out := defaults
	out.PartitionID = partitionID
	str := func(key string) string {
		v, _ := props[key].(string)
		return strings.TrimSpace(v)
	}
	if v := cleanText(str(PropBrandName), maxIssuerText); v != "" {
		out.DisplayName = v
	} else if v := cleanText(name, maxIssuerText); v != "" {
		out.DisplayName = v
	}
	if v := cleanText(str(PropLegalName), maxIssuerText); v != "" {
		out.LegalName = v
	}
	if v := cleanMultiline(str(PropLegalAddress), maxIssuerAddress); v != "" {
		out.Address = v
	}
	if v := cleanText(str(PropTaxID), 50); v != "" {
		out.TaxID = v
	}
	if v := str(PropBrandLogoURL); isHTTPSURL(v) {
		out.LogoURL = v
	}
	if v := str(PropBrandPrimary); hexColourRe.MatchString(v) {
		out.PrimaryColour = strings.ToLower(v)
	}
	if v := str(PropSupportEmail); v != "" {
		if addr, err := mail.ParseAddress(v); err == nil && addr.Name == "" && len(addr.Address) <= maxIssuerURL {
			out.SupportEmail = addr.Address
		}
	}
	if v := str(PropSupportURL); isHTTPSURL(v) {
		out.SupportURL = v
	}
	if v := cleanMultiline(str(PropDocumentFooter), maxIssuerFooter); v != "" {
		out.Footer = v
	}
	if v := strings.ToUpper(str(PropInvoicePrefix)); prefixRe.MatchString(v) {
		out.InvoicePrefix = v
	}
	if v := strings.ToUpper(str(PropReceiptPrefix)); prefixRe.MatchString(v) {
		out.ReceiptPrefix = v
	}
	if v := strings.ToUpper(str(PropCreditNotePrefix)); prefixRe.MatchString(v) {
		out.CreditNotePrefix = v
	}
	switch v := props[PropAllowPartPayments].(type) {
	case bool:
		out.AllowPartPayments = v
	case string:
		out.AllowPartPayments = strings.EqualFold(strings.TrimSpace(v), "true")
	}
	return out
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// cleanText keeps printable single-line text up to maxLen runes.
func cleanText(s string, maxLen int) string {
	s = strings.Join(strings.Fields(strings.Map(dropControl, s)), " ")
	return truncateRunes(s, maxLen)
}

// cleanMultiline keeps printable text and line breaks up to maxLen runes.
func cleanMultiline(s string, maxLen int) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	kept := make([]string, 0, len(lines))
	for _, l := range lines {
		if l = cleanText(l, maxLen); l != "" {
			kept = append(kept, l)
		}
	}
	return truncateRunes(strings.Join(kept, "\n"), maxLen)
}

func dropControl(r rune) rune {
	if r < 0x20 || r == 0x7f {
		return ' '
	}
	return r
}

func truncateRunes(s string, maxLen int) string {
	if utf8.RuneCountInString(s) <= maxLen {
		return s
	}
	return string([]rune(s)[:maxLen])
}

func isHTTPSURL(raw string) bool {
	if raw == "" || len(raw) > maxIssuerURL {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}
