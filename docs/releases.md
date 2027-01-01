# Release Process

Every Asterfield repository releases the same way. This document is identical in
all of them; only the verification section is specific to Branchy.

See [`versioning.md`](versioning.md) for what the numbers mean and why
pre-releases are tagged on `dev` and stable versions on `main`.

## The changelog is the release notes

`CHANGELOG.md` is the source of truth for history, and the release workflow reads
it directly — the GitHub Release body is the `## <tag>` section, copied verbatim.
There is no second place to write release notes, and no step where the two can
disagree.

Which means the changelog has to be written for somebody else to read:

- Put unreleased changes under `## Unreleased`, in the section that fits:
  `Added`, `Changed`, `Fixed`, `Removed`, `Security`, `Breaking`,
  `Known Limitations`.
- Record what matters to a user, an operator, or the next person deciding
  whether to upgrade. Not every refactor.
- Say what changed and why it mattered, concretely. "Fixed a bug" tells nobody
  anything.
- Call out anything an operator must act on — a new or renamed environment
  variable, a migration, a changed deployment assumption — explicitly, in its
  own entry.
- Exactly one `## Unreleased` section, always at the top. Two of them means the
  next release renames the wrong one.

## Publishing a pre-release

A pre-release is tagged on `dev`. Nothing merges anywhere.

1. Finish the work on `dev` and run the verification below.
2. Rename `## Unreleased` to the version, and open a fresh empty `## Unreleased`
   above it:

   ```text
   ## Unreleased

   ## v1.2.3-alpha.4 - 2026-09-09
   ```

3. Commit that on `dev` and push it.
4. Tag the pushed commit and push the tag:

   ```sh
   git tag -a v1.2.3-alpha.4 -m "v1.2.3-alpha.4"
   git push origin dev
   git push origin v1.2.3-alpha.4
   ```

The tag push runs `.github/workflows/release.yml`. It runs CI (`ci.yml`) on
the tagged commit first and publishes nothing unless it passed; then it
refuses the tag if it is not on `dev` or has no changelog section, builds and
publishes the image, adds its digest to the notes, and creates the GitHub
Release marked as a pre-release.

Then point the test bot at it. A pre-release nobody ran is a pre-release that
proved nothing.

## Publishing a stable release

A stable version is tagged on `main`, on the merge commit.

1. The version being promoted should already have been through at least one
   pre-release that actually ran somewhere. If it has not, say why in the
   changelog.
2. On `dev`, rename `## Unreleased` to the stable version and push.
3. Merge into `main` with a merge commit, so the tag has something to sit on:

   ```sh
   git checkout main
   git merge --no-ff dev
   git push origin main
   ```

4. Tag the merge commit and push the tag:

   ```sh
   git tag -a v1.2.3 -m "v1.2.3"
   git push origin v1.2.3
   ```

5. Deploy it, and check the running version says what it should.

## Publishing without CI

A pushed tag publishes only after CI passed on the tagged commit. When CI could
not run (an Actions outage, a spending limit) or failed for a reason that is not
the code, and the release cannot wait, publish the existing tag by hand:

```sh
gh workflow run release.yml -f tag=v1.2.3 -f reason="why CI is skipped"
```

That run skips CI and puts the reason at the top of the GitHub Release, so the
release itself says it was not checked.

## Rolling back

Do not retag and do not delete a published release. Roll back by deploying the
previous version — the images are pinned by digest, so the previous digest is
the whole rollback — and then publish a new patch that fixes what went wrong.

A version that was published is a fact about what existed. Rewriting it makes
every other record of it wrong.

## Deploying

The host is WS04. Every stack lives in `/opt/stacks/<stack>` and is driven by the
`ws04` CLI, which exists on the operator's machine and reaches the host over the
LAN. Nothing here is built on the host any more: a stack pulls the image the
release workflow published and runs that. If you find a `build:` section in a
production manifest, that is a bug, not a shortcut.

### One deploy

```sh
ws04 deploy branchy --dry-run --yes    # prints what it would do, changes nothing
ws04 deploy branchy --yes
```

`deploy` snapshots the stack's compose, env and image ids into
`/opt/stacks/.ws04/deploy-snapshots/branchy/<timestamp>`, pulls, brings the stack
up, waits up to ninety seconds for the container to report healthy, and **rolls
back on its own** if it does not. The snapshot is kept either way.

### Pointing the stack at a version

The image is chosen by one variable in the stack's env file on the host, not by
anything in this repository:

```sh
BRANCHY_IMAGE=ghcr.io/asterfield-dev/branchy@sha256:<digest>
```

Pin the **digest**, not the tag. A tag can be moved; a digest names one build
that was tested, so a rollback is one line with nothing to rebuild, and
`docker inspect` on the running container answers which commit it came from. The
digest of a release is in its GitHub Release notes. To read it off the host that
will run it, pull the tag once and ask the daemon:

```sh
docker pull ghcr.io/asterfield-dev/branchy:<tag>
docker inspect --format '{{index .RepoDigests 0}}' ghcr.io/asterfield-dev/branchy:<tag>
```

That pull used to be mandatory, and it is worth saying why it no longer is,
because the reason was never the digest. Deploying straight to
`ghcr.io/asterfield-dev/branchy@sha256:<digest>` answered `403` on a blob, and
pulling the tag first always cleared it.

The cause was the account doing the deploying. `ws04 deploy` runs as root, and
root's stored GHCR credential could not read the private package; the
pull-by-tag only worked because it was run as the login user, whose credential
can — which left the image in the shared local store for `up` to find. The
registry says which is which: asked for a manifest digest as if it were a blob,
an account that can read the package answers `404`, one that cannot answers
`403`. A `403` here is an access problem wearing a not-found costume.

So the fix is on the host, not in the recipe: make sure the account the deploy
runs as can read the package (`sudo docker login ghcr.io`), and pinning a digest
works on its own. Pulling the tag first is still a fine way to warm the layers.

Without a shell on the host, the API answers the same question:

```sh
gh api /orgs/asterfield-dev/packages/container/branchy/versions \
  --jq '.[] | select(.metadata.container.tags[]? == "<tag>") | .name'
```

The variable has no default. An unset one stops the stack with a message naming
it, rather than quietly starting something else.

### Rolling back

Set `BRANCHY_IMAGE` to the previous digest and deploy again. That is the whole
rollback — the images are still on the host, and nothing is rebuilt. Then publish
a patch that fixes what went wrong; never retag or delete the bad release.

### Moving to another address

Written for the move from `by.ws04.cc` to `branchy.asterfield.dev`. Both names
lead to the same container for a while. There is no moment without sign-in and
none without notifications, if the steps are taken in this order.

Steps 1 to 4 were taken on 1 January 2027 with `v1.2.5-alpha.2` and `v1.2.5`:
ten webhooks moved within seven seconds, and the release after it gave one
message. Step 5 is open.

1. **Tunnel.** Add `branchy.asterfield.dev` to `http://branchy:8080` beside
   `by.ws04.cc`, in the tunnel on the network `management`.
   - Check: `curl https://branchy.asterfield.dev/healthz` says `"ok":true`, and
     `curl -X POST https://branchy.asterfield.dev/webhooks/github` says
     `invalid signature`. Anything else there, a challenge of Cloudflare too,
     would meet GitHub as well.
   - Back: take the name out.
2. **OAuth App.** In the settings of the existing app on GitHub, use "Add
   callback URL" for `https://branchy.asterfield.dev/oauth/github/callback`,
   keep the old one and leave wildcard matching off for the new one.
   - Check: both are listed after "Update application".
   - Back: remove the new one.
   - Should the page take only one, leave it for now and save the new one right
     after step 3 is healthy. Until it is saved, Connect ends on "GitHub
     connection failed. Return to Telegram and try again", and trying again
     after it works. Nobody who is connected notices.
   - Do not register a new app instead. Every stored token belongs to this one,
     and an app registered since 5 January 2027 only gives tokens that expire,
     which Branchy cannot renew.
3. **Deploy.** The image of the release and its `compose.yaml` in one deploy. If
   `.env` on the host sets `PUBLIC_BASE_URL`, change it there: it goes over the
   default.
   - Never give the new address to `v1.2.4` or older. Those do not know a
     webhook at another address and register a second one.
   - Check: `/healthz` names the new version, and Connect in Telegram leads to
     GitHub and back to `branchy.asterfield.dev`.
   - Back: in step 4. A deploy that `ws04` rolls back by itself is safe: the
     webhooks move two minutes after the start, later than it waits.
4. **Webhooks.** Branchy moves them itself ([`github.md`](github.md#when-public_base_url-changes)).
   - Check: `ws04 logs branchy --since 10m` has `repo webhook moved` for each
     repository and no `repo webhook not moved`. GitHub says the same, one line
     for each repository and all at the new address:

     ```sh
     for r in $(gh repo list <owner> --limit 100 --json nameWithOwner --jq '.[].nameWithOwner'); do
       gh api "repos/$r/hooks" --jq ".[].config.url | select(endswith(\"/webhooks/github\")) | \"$r \\(.)\""
     done
     ```

     Then one push gives one message.
   - Back: `PUBLIC_BASE_URL=https://by.ws04.cc` in `.env` and deploy **the same
     image**. It moves the webhooks back in two minutes. Only then deploy an
     older one.
5. **Clean up**, when nobody wants to go back: remove the old callback from the
   OAuth App, and later `by.ws04.cc` from the tunnel. Not before no webhook is
   registered there.

`by.ws04.cc` gets no redirect rule: Branchy has no pages, and GitHub does not
follow one. A rule for the whole zone `ws04.cc` has to leave the name out:

```text
http.host ne "by.ws04.cc"
```

### What this stack needs to exist

| | |
|:--|:--|
| Stack | `branchy` — `/opt/stacks/branchy` |
| Manifest | [`deploy/ws04/compose.yaml`](deploy/ws04/compose.yaml) in this repository |
| Env file | `.env` on the host, never in git |
| Networks | `core_net` (core-postgres), `management` (the Cloudflare tunnel that terminates the GitHub OAuth callback and the repository webhooks) |

Branchy is the only stack on `management`. Without it the OAuth callback and
every GitHub webhook delivery stop arriving, and the bot looks idle rather than
broken.

### Checking what is running

```sh
ws04 container list                    # health of everything
ws04 logs branchy --since 1h
ws04 container inspect branchy     # includes the image digest
```

The bot also reports its own version — from the About card in Telegram, and from
its health endpoint where it has one. Those two and `docker inspect` should
agree; if they do not, something was deployed by hand.

## Verification

The local machine may not have `go` in `PATH`; Docker is the reliable route:

```sh
docker run --rm -v "$PWD":/src -w /src golang:1.26-alpine go test ./...
docker run --rm -v "$PWD":/src -w /src golang:1.26-alpine go vet ./...
docker compose config
```

CI additionally runs `go mod verify`, `go test -race ./...`, `govulncheck`, the
Docker build, and Compose validation.

For `beta`, `rc`, and stable: a real smoke test against live Telegram and a real
GitHub webhook delivery — `/start`, the settings keyboards in DM, a group
delivery after admin verification, and one each of `push`, `pull_request`, and
`release`.
