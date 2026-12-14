//
//  Generated code. Do not modify.
//  source: checkout/v1/checkout.proto
//

import "package:connectrpc/connect.dart" as connect;
import "checkout.pb.dart" as checkoutv1checkout;
import "checkout.connect.spec.dart" as specs;

extension type CheckoutServiceClient (connect.Transport _transport) {
  /// CreateCheckoutSession creates a single-use hosted payment session and
  /// returns the page URL the payer should be redirected to.
  Future<checkoutv1checkout.CreateCheckoutSessionResponse> createCheckoutSession(
    checkoutv1checkout.CreateCheckoutSessionRequest input, {
    connect.Headers? headers,
    connect.AbortSignal? signal,
    Function(connect.Headers)? onHeader,
    Function(connect.Headers)? onTrailer,
  }) {
    return connect.Client(_transport).unary(
      specs.CheckoutService.createCheckoutSession,
      input,
      signal: signal,
      headers: headers,
      onHeader: onHeader,
      onTrailer: onTrailer,
    );
  }

  /// GetCheckoutSession returns the current state of a checkout session;
  /// merchants poll this as one source of payment truth.
  Future<checkoutv1checkout.GetCheckoutSessionResponse> getCheckoutSession(
    checkoutv1checkout.GetCheckoutSessionRequest input, {
    connect.Headers? headers,
    connect.AbortSignal? signal,
    Function(connect.Headers)? onHeader,
    Function(connect.Headers)? onTrailer,
  }) {
    return connect.Client(_transport).unary(
      specs.CheckoutService.getCheckoutSession,
      input,
      signal: signal,
      headers: headers,
      onHeader: onHeader,
      onTrailer: onTrailer,
    );
  }

  /// CancelCheckoutSession closes an unpaid session so it takes no payment
  /// (the merchant voided what it was for). A session whose payment may
  /// still succeed is never closed under it: its prompt is settled first,
  /// and a prompt still awaiting the payer is answered FailedPrecondition
  /// (retry later). Completed and expired sessions are returned as they
  /// are. The response carries the session's final state.
  Future<checkoutv1checkout.CancelCheckoutSessionResponse> cancelCheckoutSession(
    checkoutv1checkout.CancelCheckoutSessionRequest input, {
    connect.Headers? headers,
    connect.AbortSignal? signal,
    Function(connect.Headers)? onHeader,
    Function(connect.Headers)? onTrailer,
  }) {
    return connect.Client(_transport).unary(
      specs.CheckoutService.cancelCheckoutSession,
      input,
      signal: signal,
      headers: headers,
      onHeader: onHeader,
      onTrailer: onTrailer,
    );
  }

  /// ListPaymentMethods returns the rails available for the caller's
  /// partition and the given currency / amount / locality.
  Future<checkoutv1checkout.ListPaymentMethodsResponse> listPaymentMethods(
    checkoutv1checkout.ListPaymentMethodsRequest input, {
    connect.Headers? headers,
    connect.AbortSignal? signal,
    Function(connect.Headers)? onHeader,
    Function(connect.Headers)? onTrailer,
  }) {
    return connect.Client(_transport).unary(
      specs.CheckoutService.listPaymentMethods,
      input,
      signal: signal,
      headers: headers,
      onHeader: onHeader,
      onTrailer: onTrailer,
    );
  }

  /// CreateCheckoutLink creates a reusable, shareable link that spawns a
  /// fresh checkout session per visitor.
  Future<checkoutv1checkout.CreateCheckoutLinkResponse> createCheckoutLink(
    checkoutv1checkout.CreateCheckoutLinkRequest input, {
    connect.Headers? headers,
    connect.AbortSignal? signal,
    Function(connect.Headers)? onHeader,
    Function(connect.Headers)? onTrailer,
  }) {
    return connect.Client(_transport).unary(
      specs.CheckoutService.createCheckoutLink,
      input,
      signal: signal,
      headers: headers,
      onHeader: onHeader,
      onTrailer: onTrailer,
    );
  }
}
