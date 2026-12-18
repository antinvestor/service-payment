//
//  Generated code. Do not modify.
//  source: collection/v1/collection.proto
//

import "package:connectrpc/connect.dart" as connect;
import "collection.pb.dart" as collectionv1collection;

abstract final class CollectionService {
  /// Fully-qualified name of the CollectionService service.
  static const name = 'collection.v1.CollectionService';

  /// CollectPayment opens hosted checkout for an issued invoice.
  /// Redirect the end user to data.page_url, then call ConfirmPayment with data.session_ref.
  static const collectPayment = connect.Spec(
    '/$name/CollectPayment',
    connect.StreamType.unary,
    collectionv1collection.CollectPaymentRequest.new,
    collectionv1collection.CollectPaymentResponse.new,
  );

  /// StartSubscription creates a subscription and opens checkout for any upfront fee.
  /// Redirect the end user to data.page_url when present; otherwise the subscription is already active.
  static const startSubscription = connect.Spec(
    '/$name/StartSubscription',
    connect.StreamType.unary,
    collectionv1collection.StartSubscriptionRequest.new,
    collectionv1collection.StartSubscriptionResponse.new,
  );

  /// ConfirmPayment captures a completed checkout session into billing.
  /// Source of truth is the checkout session status — never trust browser redirects alone.
  static const confirmPayment = connect.Spec(
    '/$name/ConfirmPayment',
    connect.StreamType.unary,
    collectionv1collection.ConfirmPaymentRequest.new,
    collectionv1collection.ConfirmPaymentResponse.new,
  );

  /// SyncProviderSubscription mirrors provider-managed subscription state
  /// (webhooks from Dodo) into billing. Grant provider_subscription_sync
  /// to integration service accounts only.
  static const syncProviderSubscription = connect.Spec(
    '/$name/SyncProviderSubscription',
    connect.StreamType.unary,
    collectionv1collection.SyncProviderSubscriptionRequest.new,
    collectionv1collection.SyncProviderSubscriptionResponse.new,
  );

  /// ProviderCheckout finds or records the open provider checkout of a
  /// PENDING provider-managed subscription. Integration service accounts only.
  static const providerCheckout = connect.Spec(
    '/$name/ProviderCheckout',
    connect.StreamType.unary,
    collectionv1collection.ProviderCheckoutRequest.new,
    collectionv1collection.ProviderCheckoutResponse.new,
  );

  /// ListProviderSubscriptions pages through a provider's subscriptions for
  /// reconciliation. Integration service accounts only.
  static const listProviderSubscriptions = connect.Spec(
    '/$name/ListProviderSubscriptions',
    connect.StreamType.unary,
    collectionv1collection.ListProviderSubscriptionsRequest.new,
    collectionv1collection.ListProviderSubscriptionsResponse.new,
  );

  /// CancelSubscription cancels a subscription (and voids unpaid first invoices).
  static const cancelSubscription = connect.Spec(
    '/$name/CancelSubscription',
    connect.StreamType.unary,
    collectionv1collection.CancelSubscriptionRequest.new,
    collectionv1collection.CancelSubscriptionResponse.new,
  );
}
