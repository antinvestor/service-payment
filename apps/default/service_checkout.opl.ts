import { Namespace, Context } from "@ory/keto-namespace-types"

class profile_user implements Namespace {}

class tenancy_access implements Namespace {
  related: {
    member: (profile_user | tenancy_access)[]
    service: profile_user[]
  }
}

class service_checkout implements Namespace {
  related: {
    owner: profile_user[]
    admin: profile_user[]
    operator: profile_user[]
    viewer: profile_user[]
    member: profile_user[]
    service: (profile_user | tenancy_access)[]

    granted_checkout_session_create: (profile_user | service_checkout)[]
    granted_checkout_session_view: (profile_user | service_checkout)[]
    granted_checkout_link_create: (profile_user | service_checkout)[]
  }

  permits = {
    checkout_session_create: (ctx: Context): boolean =>
      this.related.owner.includes(ctx.subject) ||
      this.related.granted_checkout_session_create.includes(ctx.subject),

    checkout_session_view: (ctx: Context): boolean =>
      this.related.owner.includes(ctx.subject) ||
      this.related.granted_checkout_session_view.includes(ctx.subject),

    checkout_link_create: (ctx: Context): boolean =>
      this.related.owner.includes(ctx.subject) ||
      this.related.granted_checkout_link_create.includes(ctx.subject),
  }
}
