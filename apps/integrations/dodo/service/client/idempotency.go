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

package client

import "context"

// headerIdempotencyKey is Dodo's idempotency header. Dodo keeps a key for 24
// hours: a retry with the same key and body returns the first response
// (idempotent-replayed: true) instead of acting twice; the same key with a
// different body is refused with 422 IDEMPOTENCY_KEY_REUSED.
// https://docs.dodopayments.com/api-reference/idempotency
const headerIdempotencyKey = "Idempotency-Key"

type idempotencyKeyCtx struct{}

// WithIdempotencyKey makes the write calls made with ctx send key, so a
// redelivered queue message or a transport retry repeats the first answer
// instead of opening a second checkout. key must identify one business
// operation (for a checkout: the prompt).
func WithIdempotencyKey(ctx context.Context, key string) context.Context {
	if key == "" {
		return ctx
	}
	return context.WithValue(ctx, idempotencyKeyCtx{}, key)
}

func idempotencyKeyFrom(ctx context.Context) string {
	key, _ := ctx.Value(idempotencyKeyCtx{}).(string)
	return key
}
