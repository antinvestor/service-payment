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

package models

import (
	"encoding/json"
	"net/url"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"github.com/lib/pq"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"
)

const (
	RouteModeTransmit   = "tx"
	RouteModeReceive    = "rx"
	RouteModeTransceive = "trx"

	// RouteTypeAny matches every payment type.
	RouteTypeAny = "any"
)

// Payment Table holds the payment details.
type Payment struct {
	data.BaseModel

	SenderProfileID   string `gorm:"type:varchar(250)"`
	SenderProfileType string `gorm:"type:varchar(50)"`
	SenderContactID   string `gorm:"type:varchar(50)"`

	RecipientProfileID   string `gorm:"type:varchar(250)"`
	RecipientProfileType string `gorm:"type:varchar(50)"`
	RecipientContactID   string `gorm:"type:varchar(50)"`

	Amount        *decimalx.Decimal `gorm:"type:numeric"                          json:"amount"`
	TransactionID string            `gorm:"type:varchar(50)"`
	ReferenceID   string            `gorm:"type:varchar(150)"`
	BatchID       string            `gorm:"type:varchar(50)"`
	RouteID       string            `gorm:"type:varchar(50)"`
	Currency      string            `gorm:"type:varchar(10)"`
	PaymentType   string            `gorm:"type:varchar(10)"`
	CostIDs       pq.StringArray    `gorm:"type:text[]"                           json:"cost_ids"`
	ReleasedAt    *time.Time
	OutBound      bool
	Extra         data.JSONMap `gorm:"index:,type:gin;option:jsonb_path_ops" json:"extra"`
}

func (model *Payment) IsReleased() bool {
	return model.ReleasedAt != nil && !model.ReleasedAt.IsZero()
}
func (model *Payment) ToAPI(status *Status, message map[string]string) *paymentv1.Payment {
	extra := data.JSONMap{}
	extra["tenant_id"] = model.TenantID
	extra["partition_id"] = model.PartitionID
	extra["access_id"] = model.AccessID
	if model.IsReleased() {
		extra["ReleaseDate"] = model.ReleasedAt.String()
	}
	for k, v := range message {
		extra[k] = v
	}

	source := &commonv1.ContactLink{
		ProfileType: model.SenderProfileType,
		ProfileId:   model.SenderProfileID,
		ContactId:   model.SenderContactID,
	}

	recipient := &commonv1.ContactLink{
		ProfileType: model.RecipientProfileType,
		ProfileId:   model.RecipientProfileID,
		ContactId:   model.RecipientContactID,
	}

	var amountVal decimalx.Decimal
	if model.Amount != nil {
		amountVal = *model.Amount
	}
	amountMoney := utilmoney.ToMoney(model.Currency, amountVal)

	payment := paymentv1.Payment{
		Id:            model.ID,
		Source:        source,
		Recipient:     recipient,
		Amount:        amountMoney,
		TransactionId: model.TransactionID,
		ReferenceId:   model.ReferenceID,
		BatchId:       model.BatchID,
		Route:         model.RouteID,
		Status:        paymentStatus(status),
		Outbound:      model.OutBound,
		Extra:         extra.ToProtoStruct(),
	}

	// Costs will be added separately after fetching from repository

	return &payment
}

// paymentStatus is status's code, or STATUS_UNKNOWN when the payment has no
// status row: Receive writes the payment and its status through separate
// events, and Send records one only for some payments.
func paymentStatus(status *Status) commonv1.STATUS {
	if status == nil {
		return commonv1.STATUS_UNKNOWN
	}
	return commonv1.STATUS(status.Status)
}

type Cost struct {
	data.BaseModel
	PaymentID string            `gorm:"type:varchar(50)"`
	Amount    *decimalx.Decimal `gorm:"type:numeric"                          json:"amount"`
	Currency  string
	Extra     data.JSONMap `gorm:"index:,type:gin;option:jsonb_path_ops" json:"extra"`
}

// Unified Status model for all entities
// Replaces PaymentStatus, PromptStatus, PaymentLinkStatus

type Status struct {
	data.BaseModel
	EntityID string `gorm:"type:varchar(50);index:idx_status_entity"`
	// idx_status_type_status serves the reconciliation scans by kind and
	// status (the oldest IN_PROCESS prompt); idx_status_entity the "latest
	// status of an entity" lookups.
	EntityType string       `gorm:"type:varchar(50);index:idx_status_entity;index:idx_status_type_status,priority:1"`
	Extra      data.JSONMap `gorm:"index:,type:gin;option:jsonb_path_ops"                                            json:"extra"`
	State      int32
	Status     int32 `gorm:"index:idx_status_type_status,priority:2"`
}

func (s *Status) ToAPI() *commonv1.StatusResponse {
	return &commonv1.StatusResponse{
		Id:     s.EntityID,
		State:  commonv1.STATE(s.State),
		Status: commonv1.STATUS(s.Status),
		Extras: s.Extra.ToProtoStruct(),
	}
}

// Deprecated: Use Status instead
// type PaymentStatus struct { ... }
// type PromptStatus struct { ... }
// type PaymentLinkStatus struct { ... }

type Route struct {
	data.BaseModel

	CounterID   string `gorm:"type:varchar(50)"`
	Name        string `gorm:"type:varchar(50)"`
	Description string `gorm:"type:text"`
	RouteType   string `gorm:"type:varchar(10)"`
	Mode        string `gorm:"type:varchar(10)"`
	// URI is set on routes the deployment declares and on no other: it may
	// carry a credential, so it is never returned or logged (see PublicURI).
	URI string `gorm:"type:varchar(255)"`
	// DestinationID is the deployment-declared route an administrator's route
	// publishes through. Empty on the deployment's own routes.
	DestinationID string `gorm:"type:varchar(50)"`
}

// DeclaredByDeployment reports whether the deployment's config wrote the
// route (repository.SyncRoutes): such a route names no destination and has no
// author, while a route made through the API always records both.
func (r *Route) DeclaredByDeployment() bool {
	return r.DestinationID == "" && r.CreatedBy == ""
}

// Offers reports whether other may publish to this route's queue: only a
// route the deployment declared is a destination, only for its own partition,
// and only for the directions and payment types it was declared for.
func (r *Route) Offers(other *Route) bool {
	return r.DeclaredByDeployment() && r.URI != "" &&
		r.TenantID != "" && r.TenantID == other.TenantID &&
		r.PartitionID != "" && r.PartitionID == other.PartitionID &&
		(r.Mode == RouteModeTransceive || r.Mode == other.Mode) &&
		(r.RouteType == RouteTypeAny || r.RouteType == other.RouteType)
}

// Carries reports whether the route takes payments in the given direction.
func (r *Route) Carries(mode string) bool {
	return r.Mode == RouteModeTransceive || r.Mode == mode
}

// PublicURI is the route's URI without credentials: the form the API shows,
// and the name an administrator chooses the destination by. It is empty for a
// URI that cannot be parsed.
func (r *Route) PublicURI() string {
	u, err := url.Parse(data.RedactURL(r.URI))
	if err != nil {
		return ""
	}
	u.User = nil
	return u.String()
}

// ToAPI converts the route; destination is the route it publishes through
// (itself when the deployment declared it), nil when it has none.
func (r *Route) ToAPI(destination *Route) *paymentv1.PaymentRoute {
	uri := ""
	if destination != nil {
		uri = destination.PublicURI()
	}
	return &paymentv1.PaymentRoute{
		Id:          r.ID,
		Name:        r.Name,
		Description: r.Description,
		RouteType:   r.RouteType,
		Mode:        r.Mode,
		Uri:         uri,
		CounterId:   r.CounterID,
		PartitionId: r.PartitionID,
	}
}

type Account struct {
	data.BaseModel
	AccountNumber string `gorm:"type:varchar(50)"`
	CountryCode   string `gorm:"type:varchar(50)"`
	Name          string `gorm:"type:varchar(50)"`
}

func (a *Account) ToAPI() *paymentv1.Account {
	return &paymentv1.Account{
		AccountNumber: a.AccountNumber,
		CountryCode:   a.CountryCode,
		Name:          a.Name,
	}
}

type Prompt struct {
	data.BaseModel
	ID                string `gorm:"type:varchar(50)"`
	SourceID          string `gorm:"type:varchar(50)"`
	SourceProfileType string `gorm:"type:varchar(50)"`
	SourceContactID   string `gorm:"type:varchar(50)"`

	RecipientID          string            `gorm:"type:varchar(50)"`
	RecipientProfileType string            `gorm:"type:varchar(50)"`
	RecipientContactID   string            `gorm:"type:varchar(50)"`
	Amount               *decimalx.Decimal `gorm:"type:numeric"                          json:"amount"`
	DateCreated          string            `gorm:"type:varchar(50)"`
	DeviceID             string            `gorm:"type:varchar(50)"`
	State                int32             `gorm:"type:integer"`
	Status               int32             `gorm:"type:integer"`
	Route                string            `gorm:"type:varchar(50)"`
	AccountID            string            `gorm:"type:varchar(50)"`
	Account              Account           `gorm:"foreignKey:AccountID;references:ID"`
	Extra                data.JSONMap      `gorm:"index:,type:gin;option:jsonb_path_ops" json:"extra"`
}

func (model *Prompt) getRecipientAccount() *paymentv1.Account {
	// This function no longer fetches from the database. Ensure the Account field is preloaded if needed.
	if model.AccountID != "" && model.Account.ID != "" {
		return &paymentv1.Account{
			AccountNumber: model.Account.AccountNumber,
			CountryCode:   model.Account.CountryCode,
			Name:          model.Account.Name,
		}
	}
	return &paymentv1.Account{}
}

func (model *Prompt) ToAPI(message map[string]string) *paymentv1.InitiatePromptRequest {
	extra := make(data.JSONMap)
	// Carry persisted prompt extras (currency, success_url, customer_email, …).
	for k, v := range model.Extra {
		extra[k] = v
	}
	// Tenancy from JWT (via BaseModel.GenID) — integrators read these for webhooks/meta.
	extra["tenant_id"] = model.TenantID
	extra["partition_id"] = model.PartitionID
	extra["access_id"] = model.AccessID
	extra["PromptID"] = model.ID

	for k, v := range message {
		extra[k] = v
	}

	var amountVal decimalx.Decimal
	if model.Amount != nil {
		amountVal = *model.Amount
	}
	amountMoney := utilmoney.ToMoney(extra.GetString("currency"), amountVal)

	prompt := paymentv1.InitiatePromptRequest{
		Id: model.ID,
		Source: &commonv1.ContactLink{
			ProfileType: model.SourceProfileType,
			ProfileId:   model.SourceID,
			ContactId:   model.SourceContactID,
		},
		Recipient: &commonv1.ContactLink{
			ProfileType: model.RecipientProfileType,
			ProfileId:   model.RecipientID,
			ContactId:   model.RecipientContactID,
		},
		Amount:           amountMoney,
		DateCreated:      model.DateCreated,
		DeviceId:         model.DeviceID,
		State:            commonv1.STATE(model.State),
		Status:           commonv1.STATUS(model.Status),
		Route:            model.Route,
		RecipientAccount: model.getRecipientAccount(),
		Extra:            extra.ToProtoStruct(),
	}

	return &prompt
}

func (model *Prompt) ToAPIStatus() *commonv1.StatusResponse {
	return &commonv1.StatusResponse{
		Id:     model.ID,
		State:  commonv1.STATE(model.State),
		Status: commonv1.STATUS(model.Status),
	}
}

// PaymentLink represents a payment link with associated customers and notifications.
type PaymentLink struct {
	data.BaseModel

	ExpiryDate      time.Time        `gorm:"type:date"         json:"expiryDate"`
	SaleDate        time.Time        `gorm:"type:date"         json:"saleDate"`
	PaymentLinkType string           `gorm:"type:varchar(20)"  json:"paymentLinkType"`
	SaleType        string           `gorm:"type:varchar(20)"  json:"saleType"`
	Name            string           `gorm:"type:varchar(100)" json:"name"`
	Description     string           `gorm:"type:text"         json:"description"`
	ExternalRef     string           `gorm:"type:varchar(50)"  json:"externalRef"`
	PaymentLinkRef  string           `gorm:"type:varchar(50)"  json:"paymentLinkRef"`
	RedirectURL     string           `gorm:"type:varchar(255)" json:"redirectURL"`
	AmountOption    string           `gorm:"type:varchar(20)"  json:"amountOption"`
	Amount          decimalx.Decimal `gorm:"type:numeric"      json:"amount"`
	Currency        string           `gorm:"type:varchar(10)"  json:"currency"`
	Customers       data.JSONMap     `gorm:"type:jsonb"        json:"customers"` // stores []Customer as JSON
	Notifications   data.JSONMap     `gorm:"type:jsonb"        json:"notifications"`
}

// Customer represents a customer for a payment link.
type Customer struct {
	FirstName           string `json:"firstName"`
	LastName            string `json:"lastName"`
	Email               string `json:"email"`
	PhoneNumber         string `json:"phoneNumber"`
	FirstAddress        string `json:"firstAddress"`
	CountryCode         string `json:"countryCode"`
	PostalOrZipCode     string `json:"postalOrZipCode"`
	CustomerExternalRef string `json:"customerExternalRef"`
}

// enum type for notification types

// NotificationType is an enum for notification types.
type NotificationType string

const (
	NotificationTypeEmail NotificationType = "EMAIL"
	NotificationTypeSMS   NotificationType = "SMS"
)

// String returns the string representation of the NotificationType.
func (n NotificationType) String() string {
	return string(n)
}

// AllNotificationTypes returns all valid NotificationType values.
func AllNotificationTypes() []NotificationType {
	return []NotificationType{
		NotificationTypeEmail,
		NotificationTypeSMS,
	}
}

// IsValid checks if the NotificationType is valid.
func (n NotificationType) IsValid() bool {
	switch n {
	case NotificationTypeEmail, NotificationTypeSMS:
		return true
	default:
		return false
	}
}

func (model *PaymentLink) ToAPI(message map[string]string) *paymentv1.CreatePaymentLinkRequest {
	extra := make(data.JSONMap)
	extra["tenant_id"] = model.TenantID
	extra["partition_id"] = model.PartitionID
	extra["access_id"] = model.AccessID
	extra["PaymentLinkID"] = model.ID

	for k, v := range message {
		extra[k] = v
	}

	amountMoney := utilmoney.ToMoney(model.Currency, model.Amount)

	paymentLink := paymentv1.PaymentLink{
		Id:              model.ID,
		ExpiryDate:      model.ExpiryDate.String(),
		SaleDate:        model.SaleDate.String(),
		PaymentLinkType: model.PaymentLinkType,
		SaleType:        model.SaleType,
		Name:            model.Name,
		Description:     model.Description,
		ExternalRef:     model.ExternalRef,
		PaymentLinkRef:  model.PaymentLinkRef,
		RedirectUrl:     model.RedirectURL,
		AmountOption:    model.AmountOption,
		Amount:          amountMoney,
		Currency:        model.Currency,
	}

	customers := make([]*paymentv1.Customer, 0)
	if len(model.Customers) > 0 {
		var customerList []Customer
		customersBytes, _ := json.Marshal(model.Customers)
		err := json.Unmarshal(customersBytes, &customerList)
		if err == nil {
			for _, customer := range customerList {
				extraC := data.JSONMap{"email": customer.Email}
				customers = append(customers, &paymentv1.Customer{
					Source: &commonv1.ContactLink{
						ProfileName: customer.FirstName + " " + customer.LastName,
						ContactId:   customer.PhoneNumber,
						Extras:      extraC.ToProtoStruct(),
					},
					FirstAddress:        customer.FirstAddress,
					CountryCode:         customer.CountryCode,
					PostalOrZipCode:     customer.PostalOrZipCode,
					CustomerExternalRef: customer.CustomerExternalRef,
				})
			}
		}
	}

	createPaymentLinkRequest := &paymentv1.CreatePaymentLinkRequest{
		PaymentLink:   &paymentLink,
		Customers:     customers,
		Notifications: make([]paymentv1.NotificationType, 0),
	}
	if len(model.Notifications) > 0 {
		var notificationTypes []NotificationType
		notificationsBytes, _ := json.Marshal(model.Notifications)
		err := json.Unmarshal(notificationsBytes, &notificationTypes)
		if err == nil {
			for _, notificationType := range notificationTypes {
				if notificationType.IsValid() {
					createPaymentLinkRequest.Notifications = append(
						createPaymentLinkRequest.Notifications,
						topaymentv1NotificationType(notificationType.String()),
					)
				}
			}
		}
	}
	return createPaymentLinkRequest
}

// Helper to map string to paymentv1.NotificationType enum.
func topaymentv1NotificationType(s string) paymentv1.NotificationType {
	switch strings.ToUpper(s) {
	case "EMAIL":
		return paymentv1.NotificationType_NOTIFICATION_TYPE_EMAIL
	case "SMS":
		return paymentv1.NotificationType_NOTIFICATION_TYPE_SMS
	default:
		return paymentv1.NotificationType_NOTIFICATION_TYPE_UNSPECIFIED
	}
}
