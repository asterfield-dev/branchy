# GitHub Integration

## OAuth

Branchy uses the GitHub OAuth App web application flow with:

- `state`
- PKCE verifier/challenge
- callback path `/oauth/github/callback`
- default scope `repo read:user`

The `repo` scope is broad. It is used for the MVP because an OAuth App needs
repository access to list private repositories and manage repository webhooks.
The future GitHub App installation flow is intentionally out of scope.

OAuth access tokens are encrypted at rest with AES-GCM. The key is derived from
`APP_SECRET`; changing `APP_SECRET` invalidates stored tokens.

## Repository Webhooks

Branchy creates or reuses one webhook per repository. It is the one at the
configured payload URL:

```text
${PUBLIC_BASE_URL}/webhooks/github
```

or, when `PUBLIC_BASE_URL` has changed since, the one Branchy recorded in
`repo_hooks`, by its id or its recorded address. A hook with the recorded id
that was pointed at another path by hand is left alone.

### When PUBLIC_BASE_URL Changes

Branchy moves the existing webhooks itself. Two minutes after a start it looks
for recorded hooks at another address, and if there are any:

1. It asks the new address the way GitHub will. An unsigned ping has to be
   refused and a signed one taken, without a redirect. Until then nothing moves.
2. It changes the address of each hook in one request, with the token of a
   subscriber GitHub lets do it. Events and the on/off state stay as they are,
   and no hook is created.
3. A hook that could not be moved does not stop the others. It is tried again
   after a minute, then at longer waits up to an hour, and the log names it.

The old address has to answer until all are moved: GitHub follows no redirect
and does not repeat a failed delivery. Changing the address back moves the
hooks back the same way. The steps for production are in
[`releases.md`](releases.md#moving-to-another-address).

Webhook configuration:

- `content_type`: `json`
- `secret`: `GITHUB_WEBHOOK_SECRET`
- `active`: `true`
- events: active subscription event union for that repository

## Signature Validation

The webhook handler reads the raw request body and validates
`X-Hub-Signature-256` with HMAC-SHA256 and constant-time comparison before
parsing the payload.

## Supported Events

- `push`: branch is parsed from `ref` and matched against the subscription's
  branch filter.
- `pull_request`: branch filtering uses the PR base branch. Subscription
  settings can include opened, merged, closed, or any combination of those
  actions.
- `release`: delivery is filtered by release type (`release`, `pre-release`, or
  both). Branch filters do not apply to release events.

Unsupported events return success without notification.
