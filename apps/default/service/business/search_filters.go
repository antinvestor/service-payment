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
	"errors"
	"strings"
	"unicode/utf8"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pitabwire/util"

	"github.com/antinvestor/service-payments/pkg/connecterr"
)

// SearchRequest.properties name payment columns that become SQL. frame's
// column check only validates the first word of a filter key ("id <> ''
// OR id" passes as "id"), so each property is matched here against an exact
// allow-list and the clause is rebuilt from that constant; caller text only
// ever travels as a bind parameter.

// paymentTextColumns are the payments text columns a query may be matched
// against by equality.
var paymentTextColumns = map[string]struct{}{
	"id": {}, "transaction_id": {}, "reference_id": {}, "batch_id": {}, "route_id": {},
	"currency": {}, "payment_type": {},
	"sender_profile_id": {}, "sender_profile_type": {}, "sender_contact_id": {},
	"recipient_profile_id": {}, "recipient_profile_type": {}, "recipient_contact_id": {},
}

// defaultPaymentSearchColumns are matched when a query names no properties.
var defaultPaymentSearchColumns = []string{"id", "transaction_id", "reference_id", "batch_id"}

// paymentSearchFilters returns the AND filters (id_query) and the OR filters
// (query matched against each requested property) for a payment search. Any
// property outside the allow-list is an InvalidArgument error.
func paymentSearchFilters(req *commonv1.SearchRequest) (and, or map[string]any, err error) {
	for field, text := range map[string]string{"id_query": req.GetIdQuery(), "query": req.GetQuery()} {
		if !storableText(text) {
			return nil, nil, connect.Errorf(connect.CodeInvalidArgument,
				"search %s: must be valid UTF-8 without NUL characters", field)
		}
	}

	if id := req.GetIdQuery(); id != "" {
		and = map[string]any{"id = ?": id}
	}

	q := req.GetQuery()
	if q == "" {
		return and, nil, nil
	}

	props := req.GetProperties()
	if len(props) == 0 {
		props = defaultPaymentSearchColumns
	}
	or = make(map[string]any, len(props))
	for _, prop := range props {
		if _, ok := paymentTextColumns[prop]; !ok {
			return nil, nil, connect.Errorf(connect.CodeInvalidArgument,
				"search properties %q: not a searchable field", prop)
		}
		or[prop+" = ?"] = q
	}
	return and, or, nil
}

// storableText reports whether Postgres can compare s with a text column:
// valid UTF-8 with no NUL character.
func storableText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// errPaymentSearchFailed is what a caller sees when a search fails inside
// the service; the cause is logged.
var errPaymentSearchFailed = connect.NewError(connect.CodeInternal, "payment search failed")

// paymentSearchError converts an error from running a payment search into
// one safe to return: connect and context errors keep their code, a
// Postgres data exception (SQLSTATE class 22) is InvalidArgument, and
// anything else is logged and returned as errPaymentSearchFailed. Database
// text never reaches the caller.
func paymentSearchError(ctx context.Context, err error) error {
	var connectErr *connect.Error
	switch {
	case errors.As(err, &connectErr):
		return connectErr
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return connecterr.From(err)
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && strings.HasPrefix(pgErr.Code, "22") {
		return connect.NewError(connect.CodeInvalidArgument, "search value is not valid")
	}
	util.Log(ctx).WithError(err).Error("payment search failed")
	return errPaymentSearchFailed
}
