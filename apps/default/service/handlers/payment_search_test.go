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
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/pitabwire/frame/v3/workerpool"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/default/service/business"
	"github.com/antinvestor/service-payments/apps/default/service/handlers"
)

// searchOnly is a PaymentBusiness whose Search streams fixed results.
type searchOnly struct {
	business.PaymentBusiness

	searchErr error
	streamErr error
}

func (s searchOnly) Search(
	ctx context.Context, _ *commonv1.SearchRequest,
) (workerpool.JobResultPipe[[]*paymentv1.Payment], error) {
	if s.searchErr != nil {
		return nil, s.searchErr
	}
	job := workerpool.NewJob[[]*paymentv1.Payment](nil)
	if err := job.WriteError(ctx, s.streamErr); err != nil {
		return nil, err
	}
	job.Close()
	return job, nil
}

func searchVia(t *testing.T, biz business.PaymentBusiness) error {
	t.Helper()
	server := connect.NewServer()
	paymentv1connect.RegisterPaymentServiceHandler(server, handlers.NewPaymentServer(biz, nil, nil, nil))
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	client := paymentv1connect.NewPaymentServiceClient(connect.NewClient(
		connecthttp.NewTransport(srv.Client(), srv.URL),
	))
	stream, err := client.Search(t.Context(), &commonv1.SearchRequest{Query: "x"})
	if err != nil {
		return err
	}
	defer func() { _ = stream.Close() }()
	for {
		if _, err = stream.Receive(); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func TestSearch_DatabaseErrorsAreNotPassedThrough(t *testing.T) {
	raw := errors.New(`ERROR: invalid byte sequence for encoding "UTF8": 0x00 (SQLSTATE 22021)`)

	for name, biz := range map[string]searchOnly{
		"error starting the search": {searchErr: raw},
		"error while streaming":     {streamErr: raw},
	} {
		t.Run(name, func(t *testing.T) {
			err := searchVia(t, biz)
			require.Error(t, err)
			require.Equal(t, connect.CodeInternal, connect.CodeOf(err))
			require.NotContains(t, strings.ToLower(err.Error()), "sqlstate", "database text leaked: %v", err)
		})
	}
}

func TestSearch_ConnectErrorsKeepTheirCode(t *testing.T) {
	invalid := connect.NewError(connect.CodeInvalidArgument, "search query: bad")
	err := searchVia(t, searchOnly{streamErr: invalid})
	require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	require.Contains(t, err.Error(), "search query: bad")
}
