# Changes made by Essera

This repository is Essera's modified version of [new-api](https://github.com/QuantumNous/new-api), licensed under the GNU AGPL v3 with the additional terms in `NOTICE`. This file lists what Essera changed, as AGPLv3 §5(a) and §7(c) ask. Every upstream file Essera modified carries a `Modified by Essera` comment at the change.

Essera adds identifiers and never removes upstream ones. The rules for Issues and Pull requests in `AGENTS.md` → Project Governance are upstream's contribution policy and apply only when contributing to new-api.

## 2026-11 — Build, deployment and observability

- **CI:** GitHub Actions workflows build the backend and frontend images, push them to Amazon ECR and deploy them to the `essera-dev` ECS cluster. The upstream workflows are kept in `.github/workflows-disabled/`.
- **Dockerfiles:** `Dockerfile.backend` and `Dockerfile.frontend`. The frontend is an nginx image that proxies the API and relay paths to the backend.
- **Observability:** OpenTelemetry export from the backend (`pkg/telemetry`) and Grafana Faro in the web frontend.
- **Dependabot:** `.github/dependabot.yml` updates Go modules, the web's bun packages, the Docker base images and GitHub Actions once a month, grouped, minor and patch only (2026-12).

## 2026-11 — Integration with the Essera Operations Console

When `ESSERA_MANAGED=true`, the Gateway is administered by the Essera Operations Console. The Console holds providers, customers, entitlements, limits, prices and settings, and publishes them as immutable configuration snapshots. The Gateway applies them and reports back. Without the variable, behaviour is upstream's.

### New code (`essera/`)

- **`essera/configsync`:** reads the configuration queue; fetches each snapshot from S3 and checks its SHA-256; keeps the last good version in the database; projects the Console's providers into channels (one channel per provider, tagged `essera/<key>`, in group `essera`). Only events naming this environment's snapshot bucket and prefix are applied, and none more than 1000 versions ahead of the active one; a version that fails on the way (not an unreadable document) is retried by the queue.
- **`essera/secrets`:** resolves provider keys from AWS Secrets Manager when a channel is selected. Channels store only a `secretsmanager:` reference, never the key.
- **`essera/auth`:** the caller of a customer request, and the customer pool's signing keys, which verify people's ID tokens at sign-in. The keys are fetched at most once a minute, so tokens naming unknown keys cannot make the Gateway call Cognito on every request. In managed mode, relay paths accept only the API keys people create (`essera/keys`); a new-api key is refused, and so is a Cognito access token. The Cognito client-credentials tokens the Console's app clients ("service credentials") once carried are no longer accepted: the Console retired those clients, and a snapshot that still lists one (`kind` `cognito_client` or none) authenticates nothing.
- **`essera/policy` and `essera/limits`:** enforce the snapshot before routing:
  - maintenance, including a scheduled window once it has begun;
  - partner, customer and end-user status;
  - approved and blocked countries;
  - models and providers;
  - monthly request, token and spend limits, checked against the totals the Console publishes from its ledger (`usage.totals` on the configuration queue, kept in the database). Spend follows authorize-then-settle, so no request kind, concurrency or node layout lets spend pass a limit beyond the known bounds below:
    - **Hold:** before a request is sent, the most it can cost is held against every level with a spend limit (`essera_spend_holds`, `limits.Authorize`): its prompt bound at the dearest price a prompt token can have, its output, the images asked for and the price per request, with the long-context prices once the prompt may pass the model's threshold (`essera/rating.Ceiling`), over the dearest provider that may serve the model. Each level's limit is checked and the hold written in one transaction under a PostgreSQL advisory lock on that level (taken in one order), and the Console's figure, the estimates and the holds are read in one statement: of requests racing for the last of a limit, those that fit pass and none past it, on any node.
    - **Text is held as it is sent** (`usage.Sending`, from `requestplugin.Egress` and `PassThrough`): from the body the provider receives, after every conversion, so a `max_tokens` the relay raised for a reasoning budget (`reasoning`, `reasoning_effort`, `thinking.budget_tokens`, a `@thinking:` model modifier) or filled with a default (Claude's) is the one held. A body that names no output is held for the model's `max_output_tokens` from the snapshot, or 128,000 when the Console publishes none; a named output is held as named, even above the published figure, since a provider that honours it (with a beta header raising the output, for example) bills it. A prompt with a document, audio, video or an image new-api does not measure (all counted with a flat figure) is held for the model's `context_window` from the snapshot, or 1,000,000 tokens. A retry that asks for more holds the difference; a request no attempt was sent for is not reported.
    - **Renewal:** the node running a request renews its hold every minute (`usage.keepHolding`), however long it streams or waits; a hold expires 10 minutes after the last renewal, so only a crashed node's holds ever lapse.
    - **Settle:** when the request ends, its usage event is queued, what it came to (`essera/rating.Billable`, the Console's rules; the shared vectors in `essera/rating/testdata/pricing-vectors.json` pin both) is written as its estimate (`essera_spend_estimates`, by event id) and the hold released, in one transaction (`usage.Finished`; `limits.SettleHold` for a task). If counting fails, `usage.Finished` still queues the event on its own and logs `essera: ALERT counting usage event …`; the request's hold then stands for its spend until it lapses. An estimate counts until the Console's totals cover its usage event: until the event was sent (the outbox notes the send time) before the totals' `as_of` less 10 seconds for the clocks (`limits.SentMargin`). An event not yet sent, or never sent (SQS refusing it), keeps its estimate counting, however far ahead the Console's `as_of` is.
    - **Wallets:** an organization the snapshot marks `prepaid` also spends from its wallet, which `usage.totals` carries with its totals: `credited`, `overdraft` and `spent`, kept in `essera_wallets`. What is left is `credited` + `overdraft` − `spent` − the estimates `spent` does not cover yet − the live holds, of every month (`limits.walletOf`, one statement); a wallet knows no months. Requests are refused for "funds" once nothing is left; its monthly limits apply beside it. `credited` and `overdraft` are ordered by the event's `read_at` and `spent` by its `as_of`, so a top-up counts at once even while the Console's `as_of` stands still, and spend the Gateway still estimates is never taken twice. A prepaid organization whose wallet was not published in its currency is refused with 503 `essera_unavailable`. Holds against a wallet are written under a lock of its own beside the month's. A request is held, estimated and settled in the month it began (`policy.Request.Month`), the month the Console dates its usage event by. Estimates of earlier months are dropped once the Console counted them; one never sent keeps taking from its wallet.
    - **`X-Essera-Limit-Remaining`** (`policy.tellRemaining`): what is left before the request, to the cent below, of the caller's own limit only: the customer's wallet or monthly spend limit, whichever is less, for a key of the customer's owner; the end user's spend limit for a request made for an end user. Never a partner's balance, nor the customer's to an end user.
    - **The `as_of` contract** (the Console's side, `usage.totals`): every usage event the Gateway sent before `as_of` is in the totals. The Console advances `as_of` only after it observed the usage queue drained with nothing in flight, and holds it while its ingest fails or the dead-letter queue holds anything. A subject the newest totals do not list used nothing up to their `as_of`.
    - **Refusal:** a hold that does not fit is refused with 429, or 402 when the wallet cannot cover it, and says what the request may cost and, when a shorter answer would fit, the caller's own field and value: `max_tokens`, `max_completion_tokens`, `max_output_tokens` (`/v1/responses`) or `generationConfig.maxOutputTokens`, per answer when `n` asks for several; none when the relay raised the output past the caller's field. A wallet reads 402 `essera_funds_exhausted` (client libraries retry a 429 on their own, and no retry brings money), a monthly limit 429 `essera_quota_exceeded`.
    - **Every other kind holds when the relay takes it** (`usage.asked`): embeddings for the prompt and each input as the image or text it is; rerank for the search units of its documents, a token counted for every byte; an image edit for the images asked for; a video or audio embedding task for the seconds up to `end_sec`, or the four hours a task can take (the media's own length is not trusted), kept for up to 12 hours until `usage.TaskEnded` counts what the task came to and releases it; a Realtime session one stretch of 10,000 tokens of each kind at a time, held again by `usage.Progress` at each of Bedrock's usage reports, and ended with an `error` event once another stretch cannot be held (`relay/channel/aws/essera_sonic.go`).
    - **Known bounds:** the prompt bound is new-api's token estimate plus a quarter plus 256 tokens, short of a prompt the estimate misjudges by more; media are held for the context window. A Realtime session can pass the limit by what Bedrock bills between two of its usage reports beyond the stretch held. A request is held once for all its attempts; Bedrock may bill an earlier attempt that timed out. Two clocks further apart than 10 seconds would let an estimate drop before the Console counts it. The Responses WebSocket (`GET /v1/responses`) runs outside `controller.Relay` and would be neither held nor reported; a managed gateway refuses it to every key with 404 `essera_not_available` (`essera/managed`), tested for a prepaid customer's key in `Authorization` and in the WebSocket protocol.
- **Snapshot entitlements:** each account level publishes countries, providers, models, monthly request, token and spend limits, currency and billing cycle; a child narrows its parent. A field the Gateway does not read is ignored, so a snapshot from an older Console that still carries the account's pricing plan applies as before.
- **`essera/providerlimits`:** applies each provider's settings from the snapshot to every attempt:
  - the rate limit in requests per minute, counted across nodes in the database, with 429 `essera_provider_rate_limited` past it;
  - the provider's retries as the request's retry budget;
  - its timeout as the time the provider has to start answering.
- **`essera/usage`:** one `usage.recorded` event per request a customer had served, sent to the usage queue through a database outbox (events SQS keeps refusing are set aside after 20 attempts, so they never hold back the rest). Images are counted as settled, audio in minutes of sound. The event measures and names no rate version; the Console rates it. Tokens are reported as Bedrock billed them, each priced apart: uncached input, prompt-cache reads, cache writes with the 5-minute TTL (a write total without a TTL split counts as 5-minute writes) and with the 1-hour TTL, and output (reasoning included); an embeddings request also reports the images Bedrock prices per image (Titan Multimodal, Cohere Embed v3, Nova Multimodal Embeddings, Marengo) and the texts it prices per text request (Marengo, `input_text_units`, with no tokens); an image edit reports the images Bedrock made and a rerank, with modality `rerank`, its search units, both in `generated_units`. `essera/metering` keeps the units the Bedrock adaptor read from the provider's own usage on every route (Converse and ConverseStream, InvokeModel for Claude, Mantle, embeddings, `/v1/responses`); the monthly token limit counts them all.
- **`essera/stats` and `essera/bridge`:** request statistics, and the internal API the Console's backend reads (`/internal/essera/v1`: state and active configuration version, a provider's connection test, a provider's telemetry, the traffic of the last hour, day or week: requests, latency, HTTP statuses, denials and each provider's availability, latency, retries and timeouts; and a model probe). It is reached inside the cluster only.
- **`essera/servicetrust`:** authenticates the Console's backend on the internal API by its AWS role. The backend sends an `sts:GetCallerIdentity` request signed by its task role; the Gateway forwards it to STS (its global or a regional endpoint, nothing else) and serves only the ARNs in `ESSERA_TRUSTED_PRINCIPALS`. A header named twice is refused, and a verified identity is not reused past its signature's lifetime. No secret is shared.
- **`essera/bootstrap`:** sets up the service user and token that customer requests run as. Its group's ratio is zero, so new-api neither reserves nor charges quota; the Console bills. It turns off new-api's consume log, which would duplicate the Console's ledger, and replaces the default root password. It names the gateway for Essera (`ESSERA_SYSTEM_NAME`, `ESSERA_LOGO`).
- **`essera/managed`:** in managed mode, refuses local edits of what the Console owns (channels, users, tokens, prices, models) and of plugins, deployments and sign-in providers, closing an account, and new-api's OAuth sign-in, and closes the features a managed gateway does not offer (below). A person may create and delete their own keys. A person's API key may only POST to `/v1/chat/completions`, `/v1/responses`, `/v1/messages`, `/v1/embeddings`, `/v1/embeddings/tasks`, `/v1/rerank` and `/v1/images/edits` and GET `/v1/models`, `/v1/realtime` (the Realtime WebSocket, below) and `/v1/embeddings/tasks/:task_id`; a GET on `/v1/responses` would open a WebSocket whose calls are not accounted for.
- **Video and audio embeddings (`essera/embeddingtasks`, `relay/channel/aws/essera_marengo.go`):** TwelveLabs Marengo Embed 3.0 embeds texts and images on `/v1/embeddings` (one InvokeModel call each), and one video or audio, given as a base64 data URL with Marengo's options (`start_sec`, `end_sec`, `embedding_option`, `embedding_scope`, `embedding_type`, `segmentation`), as a task: `POST /v1/embeddings/tasks` goes through the relay like any request (policy, request quota, provider rate limit and retries) and starts `StartAsyncInvoke` on the base model with the task role, writing to `s3://$BEDROCK_OUTPUT_BUCKET/embedding-tasks/<task>/`; it answers the task in new-api's task shape (`task_id`, `status` `SUBMITTED`, `IN_PROGRESS`, `SUCCESS` or `FAILURE`). The task is kept with its customer and end user in `essera_embedding_tasks`; the master node polls it with `GetAsyncInvoke` every 10 seconds, and `GET /v1/embeddings/tasks/:task_id` polls it too and, once done, returns its embeddings (each clip or asset with its option, scope, start and end) read from the bucket, which keeps them 7 days. The customer reads their tasks, an end user only their own. When it ends, its one `usage.recorded` event is written: modality `embedding`, `input_video_seconds` or `input_audio_seconds` the seconds of media Bedrock processed (from the earliest start to the latest end of its embeddings, rounded up to the second), or `failed` with no units.
- **`essera/configsync` people:** each person the snapshot publishes (`accounts.people`) becomes one new-api user, linked by `oidc_id` = Cognito sub and the `essera_people` table, with new-api's common-user role and the person's Gateway role, `admin` or `user`, in `essera_people`; an admin is never a new-api administrator. Nothing else of the person is kept. A person removed or suspended in the Console is disabled at the next version, and their sessions and Cognito sign-ins end at once.
- **`essera/identity`:** the Gateway's own sign-in for people, through the Cognito user-pool API of the customer pool (no hosted page, no redirect): `InitiateAuth` `USER_AUTH`, then `RespondToAuthChallenge` with the emailed code (`ESSERA_SIGN_IN=email_otp`, the default) or the password (`password`), and a new password on a first password sign-in. The Cognito session between two steps stays on the server, sealed, behind an HttpOnly cookie, and each step is spent when used. Every wrong email, password or code, unknown or disabled user and inactive person gets the same answer; an unknown email is asked for a code too. Steps are throttled per email and per IP across nodes. The ID token is verified against the pool's keys, issuer, app client and use, and its sub must be an active person. The Cognito refresh token is kept sealed on the server with the Gateway session; each session refresh renews it (`GetTokensFromRefreshToken`, or `REFRESH_TOKEN_AUTH` without rotation) and ends the person's sessions when Cognito refuses it or the person is no longer active; signing out revokes it (`RevokeToken`). Operators (root) keep new-api's password sign-in; nobody else may use it.
- **`essera/keys`:** a person creates their own `sk-` keys (90 days unless shorter is chosen) and deletes them. The Gateway keeps only the key's id; the key is shown once. `credential.created` and `credential.revoked` go to the Console on the usage queue through the outbox, with a `type`. On relay a key is accepted only while the active snapshot publishes it as an `api_key` credential with its id and SHA-256, unexpired, of an active person of the same customer, and it is not deleted on the Gateway; it then runs as that customer and, for role `user`, that end user, through the Console's policy, limits and usage, with the key id as `credential_ref`.
- **`essera/consoleapi`:** reads the Console's internal API (`/internal/v1` at `CONSOLE_INTERNAL_URL`) for a signed-in person: their account, usage, usage totals, audit, prices and the tenant's people, and asks the Console to add, suspend, reactivate or remove an end user. Each call proves the Gateway's task role with a signed `sts:GetCallerIdentity` for the audience `essera-console-<env>` (`essera/servicetrust.Identity`, the Console's own mechanism the other way round) and names the person in `X-Essera-Person`. When the Console does not answer, the pages say the data is temporarily unavailable; relay never depends on it.
- **Pages of the Console's people:** usage logs (with each request's cache reads and writes and its charges unit by unit, as the Console rated them), their totals, the dashboard series, audit and the account summary (spend, limits and what is left) come from the Console in new-api's response formats; the Gateway calculates no money. The Model Square shows a signed-in person only the models relay lets them call (`policy.Available`), with the prices the Console gives for them (cache read, cache writes, long-context and per-input-image prices on their own lines), and a person who is not active nothing; a guest sees the snapshot's active models without prices. An admin sees their customer's people on the Users page and adds, suspends, reactivates and removes users there; the Gateway checks that the caller is an active admin and the target a user (role `user`) of the same customer, never an admin or themselves, before the Console does the same. Operators keep new-api's own pages.
- **Model metrics (`essera/probes`, `controller/essera_metrics.go`):** the Console measures each model's availability, time to first token and output speed, from every customer's requests and its own probes, and is their only source. The Model Square shows a signed-in person, on each model's card and at the top of its details, its availability, median time to first token, output tokens per second over the last 24 hours and when it was last checked (`GET /internal/v1/model-metrics`); a guest sees none, and while the Console does not answer nothing is shown, never old or zero figures. The details' Performance tab, the Gateway's own counts, is not shown in managed mode. `GET /api/essera/platform-metrics`, open to guests, gives the landing page the platform's availability and median time to first token over 7 days (`/internal/v1/model-metrics/platform`, read at most once a minute; `data` is null while the Console does not answer). The Console runs its probes through the internal API, `POST /internal/essera/v1/probes` (`essera/probes`): the Gateway calls the model straight through the provider's channel with its configured key, as the connection test does, with a one-word prompt and a one-token streamed answer (or a one-word embedding), and answers the outcome, error class, latency, time to first token, tokens and the provider's request id. A probe is no customer's request: no caller, policy, limits or usage event, and the Gateway's traffic counts leave it out; the Console keeps and prices it in its own table.
- **Playground:** runs as the signed-in person, through the same policy, limits and usage as their API calls; anyone else is refused.
- **Model lists:** a person's model list (`/api/user/models`, used by the playground) holds only what relay lets them call (`policy.Available`, the rules `policy.Evaluate` applies): active models of active providers within the customer's entitlements and, for a user, their own limits; nothing while they are not active.
- **Service status:** the Overview shows an admin a "Service status" panel in place of new-api's Uptime Kuma panel, from the Console's `GET /internal/v1/status` through `GET /api/essera/status` (admins only): one line for the AI Gateway as a whole, naming no provider: the state (operational, degraded, down or maintenance; degraded when its providers differ) with a status dot, the mean availability and median latency of its providers over the last hour (for a provider idle that hour, the last day's or week's, or the last connection test's latency), and when it was last checked, and a banner for maintenance Essera announced. The Gateway sums the Console's per-provider answer up itself, so no provider's name, region or figures reach the browser. A user does not see it, and while the Console does not answer the panel says the status is temporarily unavailable. `/api/uptime/status` stays closed.
- **No provider named:** a managed gateway names no provider to the people it serves. The Model Square has no vendors and no vendor filter, and lists a model that several providers offer once (by the first that offers it); its prices and metrics, and the usage logs' details, carry no provider key. The usage logs show no provider icon next to a model, `/v1/models` gives every model `owned_by: essera`, a model that recently failed reads "This model is currently returning errors", and the landing page and the API docs (English and Chinese) say only that models run in the United States. An error a provider returns to a caller names neither it nor its cloud (`essera/providernames`, hooked where `controller/relay.go` answers an error): AWS, Amazon Bedrock, Bedrock, OpenAI and Anthropic read "the model provider"; lowercase model ids are kept.
- **Groups:** everyone is in group `essera`; group choices are hidden, and the Model Square, its model details and the usage logs show no group.
- **`web/src/features/essera`:** in managed mode, the Essera sign-in (email, then the emailed code with resend and expiry, or the password and a first new password), without a link to the operators' sign-in, which only `/sign-in?operator=1` opens; creating a key with only a name and an expiry and showing it once, with a ready-to-run example request; and a badge in the admin header says the Console administers the gateway, and its tooltip says what is changed there.

- **Prompt caching where the Console bills it:** on a managed gateway a request keeps its caching markers only for a model whose cache units have both a cost rate and a selling price that covers them for the caller (the end user's, the customer's, its partner's or the standard price) in the snapshot (`policy.PromptCaching`): cache reads and 5-minute writes, plus the long-context cache units for a model with long-context costs. A 1-hour TTL is kept only when the 1-hour writes are priced too, else dropped so the write is a 5-minute one. For any other model, and for a request without an Essera caller, `cache_control` and `prompt_cache_*` are dropped from Anthropic Messages bodies (InvokeModel and Mantle) and Converse gets no `cachePoint` (`relay/channel/aws/essera_caching.go`).

### What a managed gateway does not offer

One deny-list in `essera/managed` closes what the Gateway does not use when the Console administers it. Upstream code stays in place, so upstream merges stay easy; the web UI hides the matching entry points.

- **Closed to everyone** (`managed.Guard`, 404 `essera_not_available`):
  - Midjourney, Suno, video and tasks, and their logs: `/mj/*`, `/:mode/mj/*`, `/suno/*`, `/v1/video*`, `/v1/videos*`, `/v1/tasks*`, `/api/mj/*`, `/api/task*`;
  - new-api's OAuth sign-in and binding (GitHub, Discord, LinuxDO, Telegram, WeChat, OIDC, custom providers, email binding), password reset and emailed codes: `/api/oauth/*`, `/api/verification`, `/api/reset_password`, `/api/user/reset`;
  - the wallet, payments and their callbacks, subscriptions, redemption codes, referrals and check-in: `/api/user/topup*`, `/api/user/amount`, `/api/user/pay`, `/api/user/stripe/*`, `/api/user/creem/*`, `/api/user/waffo/*`, `/api/user/waffo-pancake/*`, `/api/user/aff`, `/api/user/aff_transfer`, `/api/user/epay/*`, `/api/user/checkin`, `/api/stripe|creem|waffo|waffo-pancake/webhook*`, `/api/subscription/*`, `/api/redemption/*`;
  - content the Console does not publish, and figures worked out from every customer's traffic or prices: `/api/about`, `/api/notice`, `/api/uptime/status`, `/api/rankings`, `/api/ratio_config`;
  - a new-api key's quota and logs: `/api/usage/token`, `/api/log/token`.
- **Closed to people, kept for operators (root)** (`managed.PersonRouteRefused`, called by dashboard authentication once the role is known; 404): new-api's access tokens `/api/user/access_tokens*`, Passkeys `/api/user/passkey*` (the operators' Passkey sign-in stays), two-factor authentication `/api/user/2fa/*`, step-up verification `/api/verify*`, sign-in bindings `/api/user/oauth/bindings*`, and the notification, unpriced-model and IP-recording settings `PUT /api/user/setting`. A person's unpriced-model setting stays on, as the people projection sets it: the Console prices every request.
- **Already refused before this change, unchanged:** a person's password or username (`PUT /api/user/self`, 409), closing an account (`DELETE /api/user/self`, 409), self-registration (`/api/user/register`, 409), reading a key back for chat deep links (`POST /api/token/:id/key`, `/api/token/batch/keys`, 409), and new-api's balance for keys (`/dashboard/billing/*`, `/v1/dashboard/billing/*`, 404 to keys).
- **Relay:** legacy completions, image generation, audio, moderations, realtime, Gemini's format (`/v1/models/*` POST, `/v1beta/*`) and response compaction are refused to API keys (404): Bedrock serves none of them in the Console's region, or they produce no usage event. Plugin-defined routes need a key too, so the same rule closes them.
- **`/api/status`** (`managed.TrimStatus`): no chat links (`chats`), no documentation link (`docs_link`), and announcements, uptime, check-in, registration and new-api's OAuth sign-in switched off.
- **Web UI** in managed mode: no Chat clients in the sidebar and no `/chat` or `/chat2link` pages; no Docs, About or Rankings link, no docs.newapi.pro link on the home page or in the footer, and the About, Rankings, sign-up, password reset and OAuth pages go to the home page; no notifications bell; the playground has no Search button; the sidebar settings offer no switch for chat clients, drawing and task logs or the wallet. A person's profile has no notification or unpriced-model settings, and their Security & Access page has only their login sessions. The usage logs ask nothing about subscriptions, and operators' user actions offer none.

### Upstream files changed

| File | Change |
| --- | --- |
| `main.go` | Starts the integration before the node sync; installs the managed-mode guard |
| `middleware/auth.go` | `TokenAuth` hands a customer's API key to the integration before the key is split, and narrows the service token's models to the customer's |
| `middleware/essera.go` (new) | The customer authentication and policy middleware |
| `middleware/utils.go` | Counts a customer's request that new-api refuses after the Essera policy (a model outside the entitlements, no channel), which never reaches relay |
| `controller/relay.go` | Reports every finished relay request to the integration; reserves a customer's request against its quotas; admits each attempt against the provider's rate limit and takes the provider's retries as the retry budget |
| `relay/channel/api_request.go` | Bounds the wait for a provider's answer by the provider's timeout |
| `relay/requestplugin/relay.go` | The final body of every attempt (`Egress`, `PassThrough`) passes the spend hold (`essera/usage.Sending`) once the request plugins let it through |
| `controller/essera.go` (new) | Runs the Console's connection tests through new-api's channel test |
| `router/main.go` | Registers the internal API |
| `router/relay-router.go` | `POST /v1/embeddings/tasks` through the relay and `GET /v1/embeddings/tasks/:task_id` (`essera/embeddingtasks`) |
| `controller/misc.go` | `/api/status` says whether the gateway is managed (`essera_managed`) |
| `web/src/components/layout/components/app-header.tsx` | Shows the managed badge |
| `model/channel.go` | `GetNextEnabledKey` resolves a key that is a Secrets Manager reference |
| `model/essera_hooks.go` (new) | The hook that resolution goes through |
| `dto/channel_constraints.go`, `model/channel_constraint.go` | A channel filter that limits a model to the providers a customer may use |
| `web/src/components/layout/components/footer.tsx`, `web/src/i18n/locales/*.json` | The footer shows the AGPLv3 §7(b) notice from `NOTICE` verbatim (on a managed gateway: a link to the Open-source notices page that carries it); the locales also carry the managed badge's texts |
| `controller/essera.go` | The Essera sign-in handlers, a person's key creation, and refusing a person's username or password change |
| `controller/auth_session.go` | A session refresh renews the Cognito sign-in behind it; signing out revokes it |
| `controller/user.go` | Only operators sign in with new-api's password or Passkey; a person cannot change their username or set a password; a person's model list is what relay lets them call |
| `controller/token.go` | Creating and deleting a key is a person's Console credential |
| `controller/misc.go` | `/api/status` says how people sign in (`essera_sign_in`) |
| `controller/misc.go` | On a managed gateway, `/api/status` gives the public address (`ESSERA_PUBLIC_URL`) as `server_address` |
| `web/src/features/dashboard/components/overview/overview-dashboard.tsx` | In managed mode, the first request names the public address and `$ESSERA_API_KEY`, and Copy does not read the key back |
| `router/api-router.go`, `router/access_token_scope_test.go` | The anonymous `/api/essera/sign-in` and `/api/essera/platform-metrics` routes |
| `controller/channel-test.go` | A model probe shapes the channel test's request (one word, one token) and gets its usage and timing back |
| `router/relay-router.go` | The playground runs through the Essera policy |
| `service/group.go` | A managed gateway offers only the `essera` group |
| `web/src/features/auth/sign-in/index.tsx` | The Essera sign-in in managed mode |
| `web/src/features/keys/components/*` | In managed mode, the key is shown once; edit, enable, reveal, quota and group are hidden |
| `web/src/components/model-group-selector.tsx`, `web/src/features/playground/components/input/playground-input-controls.tsx` | The playground hides the group choice in managed mode |
| `controller/relay.go`, `controller/model.go` | On a managed gateway an error answered to a caller names no provider (`providernames.Scrub`), and `/v1/models` gives every model `owned_by: essera` |
| `controller/essera_pages.go` (new) | The pages of the Console's people, the tenant's people, the service status and the Model Square |
| `controller/log.go`, `controller/usedata.go`, `controller/access_token.go`, `controller/user.go`, `controller/pricing.go` | A person's usage logs, dashboard, audit and account summary, and the managed Model Square, come from the Console |
| `router/api-router.go`, `middleware/access_token_routes.go` | The admin's `/api/essera/people` routes, browser sessions only |
| `router/api-router.go`, `middleware/access_token_routes.go` | The admin's `/api/essera/status` route, browser sessions only |
| `essera/awsx/awsx.go` | The task role's credentials, to sign the Gateway's identity |
| `web/src/features/essera/*`, `web/src/features/pricing/*`, `web/src/features/usage-logs/*`, `web/src/features/dashboard/*`, `web/src/features/profile/*`, `web/src/hooks/use-sidebar-*.ts`, `web/src/routes/_authenticated/route.tsx`, `web/src/routes/_authenticated/users/index.tsx`, `web/src/components/layout/components/mobile-drawer.tsx`, `web/src/stores/auth-store.ts` | In managed mode: the Console's figures, the tenant's people and the service status for its admin, the Model Square's models and prices, and the menus and pages the Console owns closed |
| `web/src/features/pricing/*` | In managed mode, no groups; the cards and the model details show the Console's model metrics, and the Gateway's own performance counts are neither fetched nor shown |
| `web/src/features/usage-logs/audit/lib/audit-details.ts` | Names each of the Console's audit events by its action ("API key created", "User suspended"), with the raw action for one it does not know |
| `web/src/routes/(auth)/sign-in.tsx`, `web/src/features/auth/sign-in/index.tsx` | The operators' sign-in only at `/sign-in?operator=1` on a managed gateway |
| `web/src/components/layout/components/public-header.tsx` | The compact header is wide enough for the Essera name and every link |
| `essera/managed/managed.go` | The managed-mode deny-lists: routes closed to everyone, routes closed to people, the relay routes a key may call, and the `/api/status` trim |
| `middleware/auth.go` | Dashboard authentication refuses a person the routes closed to people |
| `controller/misc.go` | `/api/status` is trimmed in managed mode |
| `web/src/features/essera/menu.ts`, `web/src/features/essera/use-essera-managed.ts`, `web/src/routes/__root.tsx` | The pages a managed gateway does not serve, public ones included; who is one of the Console's people |
| `web/src/hooks/use-top-nav-links.ts`, `web/src/features/home/components/sections/hero.tsx`, `web/src/components/layout/components/footer.tsx` | No Docs, About or Rankings link and no docs.newapi.pro link in managed mode; Get Started opens the sign-in |
| `web/src/hooks/use-notifications.ts`, `web/src/components/layout/components/app-header.tsx`, `web/src/components/layout/components/public-header.tsx` | No notifications bell, and no notice request, in managed mode |
| `web/src/features/playground/components/input/playground-input-tools.tsx` | No Search button in managed mode |
| `web/src/features/profile/index.tsx`, `web/src/features/profile/components/sidebar-modules-card.tsx`, `web/src/features/security/index.tsx` | A person's profile and Security & Access page in managed mode |
| `web/src/features/auth/sign-in/components/user-auth-form.tsx`, `web/src/features/usage-logs/components/usage-logs-table.tsx`, `web/src/features/users/components/data-table-row-actions.tsx` | No password reset link, subscription lookup or subscription action in managed mode |
| `go.mod`, `go.sum`, `THIRD-PARTY-LICENSES.md` | AWS SDK modules for S3, SQS, Secrets Manager and shared configuration, and go-jose for the customer pool's signing keys (Apache-2.0) |

| `controller/misc.go`, `essera/managed/managed.go`, `essera/snapshot/view.go` | On a managed gateway, `/api/status` gives the landing page the live count of the catalog's active models and of their families (`essera_catalog`); it names no account |
| `controller/essera.go` | On a managed gateway nobody saves an interface language (`PUT /api/user/self` with `language`, 404 `essera_not_available`): the gateway is English only |
| `web/src/styles/*.css`, `web/index.html`, `web/src/context/*`, `web/src/components/theme-*.tsx`, `web/src/components/config-drawer.tsx`, `web/src/components/command-menu.tsx`, `web/src/components/language-switcher.tsx`, `web/src/components/ui/sidebar.tsx`, `web/src/components/layout/components/*`, `web/src/hooks/use-sidebar-data.ts`, `web/src/hooks/use-top-nav-links.ts`, `web/src/i18n/config.ts`, `web/src/lib/status-query.ts`, `web/src/main.tsx`, `web/src/features/auth/*`, `web/src/features/home/index.tsx`, `web/src/features/profile/index.tsx`, `web/src/features/dashboard/components/*` | The Essera design (below) |

### Settings

| Variable | Meaning |
| --- | --- |
| `ESSERA_MANAGED` | `true` turns the integration on |
| `ESSERA_ENVIRONMENT` | `dev`, `uat` or `prod`; names the queues (`essera-{env}-config-updates`, `essera-{env}-usage-events`) |
| `ESSERA_TRUSTED_PRINCIPALS` | IAM ARN patterns allowed to call the internal API, e.g. `arn:aws:sts::<account>:assumed-role/essera-dev-task/*` |
| `ESSERA_PROVIDER_TYPES` | Optional adapter per provider key, `{"acme-llm": 1}`, for keys the defaults do not recognise |
| `ESSERA_FALLBACK_POLICIES` | Optional, `{"fallback/openai-to-azure": ["azure-openai"]}` |
| `ESSERA_OIDC_ISSUER`, `ESSERA_OIDC_CLIENT_ID`, `ESSERA_OIDC_CLIENT_SECRET` | The customer pool (`https://cognito-idp.<region>.amazonaws.com/<pool id>`) and the app client people sign in with |
| `CONSOLE_INTERNAL_URL` | The Console's internal API inside the cluster, e.g. `http://essera-backend:8000` |
| `ESSERA_SYSTEM_NAME`, `ESSERA_LOGO` | The name the web UI shows (default `Essera AI Gateway`) and, optionally, the address of its logo; set at start in managed mode, where the options are locked. The new-api attribution stays, on the Open-source notices page (`/legal`) the footer links to |
| `ESSERA_SIGN_IN` | `email_otp` (default; the pool must send email through SES) or `password` |
| `ESSERA_PUBLIC_URL` | Optional: the address people call the Gateway at, shown in the web UI and its example requests. Without it, the first `SESSION_COOKIE_TRUSTED_URL`; without either, new-api's `ServerAddress` |
| `BEDROCK_OUTPUT_BUCKET` | The bucket, in the Bedrock provider's region, that asynchronous invocations (embedding tasks) write to; the task role needs `bedrock:InvokeModel` and `bedrock:GetAsyncInvoke` on `async-invoke/*`, and `s3:PutObject` and `s3:GetObject` on the bucket |
| `ESSERA_AWS_ENDPOINT`, `ESSERA_JWKS_URL`, `ESSERA_COGNITO_ENDPOINT`, `ESSERA_PROVIDER_BASE_URLS` | Development only: local stand-ins for AWS, Cognito (its keys and, since 2026-12, its user-pool API) and providers |

### Database

The fork runs on PostgreSQL only. The Essera tables are:

- `essera_config_versions`
- `essera_usage_outbox`
- `essera_console_totals` (the Console's latest usage totals per subject and month)
- `essera_local_use` (requests and tokens per subject and second since the Console's totals; `essera_usage_counters` is dropped)
- `essera_spend_estimates` (what each finished request came to per subject, in millionths, and when its usage event was sent, until the Console's totals cover it)
- `essera_spend_holds` (the most each request in flight can cost, per subject with a spend limit)
- `essera_provider_minutes`
- `essera_request_stats`
- `essera_provider_errors`
- `essera_people`, `essera_keys`, `essera_cognito_sessions`, `essera_sign_in_attempts`
- `essera_embedding_tasks` (each video or audio embedding task: its customer, invocation, state and the usage event written once it ends)

They hold working state; every business record stays in the Console.

## 2026-11 — AWS Bedrock models in eu-west-1

- **Text through Converse:** every model except Claude, Amazon Nova included, goes through Converse and ConverseStream. This covers system prompts, images, documents, video, `input_audio` (Voxtral), tools, stop, sampling, max tokens, cache points and reasoning effort (GPT-oss, Nova 2; at high effort Nova 2 refuses temperature and top_p, so they are dropped). Answers are served as chat completions, Anthropic Messages or Responses. Cache reads and writes count as prompt tokens.
- **Nova 2 at high reasoning effort with a token cap:** Bedrock refuses `maxTokens` at that effort. The cap is what the caller pays at most, so the Gateway neither drops it nor lowers the effort: it answers 400 `invalid_request_error` itself, before calling Bedrock, with "Nova 2 at high reasoning effort does not accept max_tokens: remove max_tokens or use medium reasoning effort." This applies to `max_tokens` and `max_completion_tokens` on chat completions, `max_output_tokens` on Responses, and `max_tokens` on Anthropic Messages. Messages requires `max_tokens`, so Nova 2 at high effort is not available through Messages; use medium effort there, or chat completions or Responses without a cap. `xhigh` counts as high.
- **Claude** stays on InvokeModel, except on `/v1/responses`, which uses Converse for every model.
- **Embeddings:** Titan Text Embeddings v2, Titan Multimodal Embeddings, and Cohere Embed v3 and v4, through InvokeModel with each model's native body.
- **Errors:** Bedrock exceptions map to 429, 400, 403, 404, 503, 504 or 401. Rerank is refused, because it is not offered in eu-west-1. The Gemini request format is not converted for Bedrock.
- **Files:** `relay/channel/aws/adaptor.go`, `relay-aws.go`, `dto.go` and `mantle.go` were changed. `essera_runtime.go`, `essera_converse.go`, `essera_embedding.go` and `essera_bedrock_test.go` are new.
- **Inference profiles:** in eu-west-1 many models are served only through the `eu.` inference profile; Bedrock refuses their plain id with a ValidationException saying on-demand throughput isn't supported. The Gateway then calls the same request once more through the region's geographic profile (`eu.`, `us.` or `apac.`, never `global.`, so the data stays in the geography) and remembers this per channel, region and model, so later calls go straight to the profile. An id that already names a profile (`eu.`, `us.`, `apac.`, `global.`, an ARN) is never changed, any other error is not retried, and a request is never repeated once the client got any bytes. Nova 2 Lite, Claude Opus 5, Claude Sonnet 5 and Pixtral Large are added to upstream's cross-region table for `eu`, so their first call needs no retry. Usage and logs keep the catalog model; the profile is only how Bedrock is called. This covers Converse, ConverseStream, embeddings and Claude on InvokeModel, and the Console's connection test, which runs through the same adaptor. Files: `essera_runtime.go`, `adaptor.go`, `relay-aws.go` and `constants.go`.
- **Global profile for Claude Fable 5, 5.1 and 5.2 only:** Bedrock serves these three only through its `global.` inference profile, which may run outside the region's geography. On Essera's decision they, and no other model, are called as `global.<model id>` (an explicit allow-list in `essera_runtime.go`), on every route: Claude on InvokeModel and its stream, Converse and ConverseStream. Usage keeps the catalog model and the units Bedrock billed (input, output, cache reads, 5-minute and 1-hour cache writes).
- **Image and document limits:** a chat completions or Responses request with more than 20 images or 5 documents, an inline image over 3.75 MB or an inline document over 4.5 MB is refused with 400 `invalid_request_error` naming the limit, before Bedrock is called, on Converse and on Claude's InvokeModel alike. Linked media are counted; their size is left to Bedrock. Files: `essera_converse.go`, `adaptor.go`.

## 2026-11 — Playground attachments

The playground's Attach menu attaches files to a message instead of saying the feature is in development.

- **Upload photo**, paste or drop an image: PNG, JPEG, GIF or WebP of up to 3.75 MB, sent as an `image_url` part with a data URL.
- **Upload file:** text and code files (txt, md, csv, json, yaml, html, source code; up to 1 MB) are inlined as a text part headed `File: <name>`; PDF, Word and Excel files (up to 4.5 MB) are sent as an OpenAI `file` part with `file_data`, which the Bedrock adaptor maps to a Converse `document` block (Claude on InvokeModel takes PDF). A message carries up to 10 files and 5 documents; a file over a limit or of another type is left out with a message naming it.
- **Take screenshot** (`getDisplayMedia`) and **Take photo** (`getUserMedia`, with a preview to capture from) are offered only where the browser has them.
- Attachments show as chips that can be removed before sending, and on the sent message. The browser keeps a saved conversation's attachment names but not their data, so after a reload they are no longer sent.
- Whether a model takes images or documents is not known to the web UI; the Gateway's error is shown when it does not.
- **New files:** `web/src/features/essera/playground/*`.

| File | Change |
| --- | --- |
| `web/src/components/ai-elements/prompt-input.tsx` | `filterFiles` lets the caller vet the files a user adds |
| `web/src/features/playground/components/input/playground-input.tsx`, `playground-input-tools.tsx`, `lib/input/input-tool-utils.ts` | The Attach menu, the pending attachments and their limits; the stubs are gone |
| `web/src/features/playground/types.ts`, `lib/message/message-utils.ts`, `lib/message/conversation-message-utils.ts`, `hooks/use-playground-conversation.ts` | A user message carries its attachments into the chat request |
| `web/src/features/playground/components/message/playground-message-content.tsx` | A message shows the files it carried |
| `web/src/features/playground/lib/storage/storage.ts`, `storage-schema.ts`, `__tests__/storage.test.ts` | Saved messages keep attachment names, not data |
| `web/src/i18n/locales/*.json` | The attachment messages |

## 2026-11 — API documentation

- **`essera/apidocs`:** the OpenAPI 3.1 document of the customer API, written by hand in `openapi.yaml`: the routes an API key may call on a managed gateway (`GET /v1/models`, `POST /v1/chat/completions`, `/v1/responses`, `/v1/messages`, `/v1/embeddings`, `/v1/embeddings/tasks`, `/v1/rerank`, `/v1/images/edits`, `GET /v1/embeddings/tasks/{task_id}` and the Realtime WebSocket `GET /v1/realtime`, whose 101 answer is why the lint allows an operation without a 2XX), authentication, models, limits and billing, every error code, integrations and code samples. It is served as JSON, in the order it is written, at `GET /api/essera/openapi.json` to a signed-in browser session (no access tokens), with the Gateway's public address (`server_address` of `/api/status`) in place of the placeholder and, for one of the Console's people, models they may call in the examples. CI lints it with Redocly (`essera/apidocs/redocly.yaml`).
- **API Docs page:** on a managed gateway, the console sidebar lists API Docs after Audit Logs (`/docs`, signed-in only). The page renders the document with Scalar's API reference, loaded only on that page, in the app's light or dark theme. "Test request" calls the Gateway itself: no Scalar proxy, agent, MCP link, telemetry or remote fonts, and the key typed in is not stored.
- **API Docs in Chinese (2026-11):** `GET /api/essera/openapi.json?lang=zh` (also `zh-CN`, `zh-Hans`, `zhCN`) serves the document in Simplified Chinese; anything else stays English. The titles, summaries, descriptions, tag names and the introduction come from `essera/apidocs/openapi.zh.yaml`, keyed by the English text of `openapi.yaml`; paths, field names, enum values, model ids, headers, URLs, code and example payloads stay as they are. A test fails when an English text has no Chinese, when a Chinese entry has no English text left, or when the Chinese drops a code span. The API Docs page asks for the language of the interface (简体中文 reads Chinese, every other language English), reloads it when the language switches, and sets Scalar's own `zh-CN` locale for its labels.
- **`scripts/essera/verify_integrations.py`:** makes one tiny request through each integration the page lists (OpenAI Python and JavaScript, Anthropic Python, LangChain, LlamaIndex) against a running gateway and prints PASS or FAIL; clients pinned in `requirements-integrations.txt`. All 12 checks passed against Dev on 2026-11-20.

| File | Change |
| --- | --- |
| `controller/essera.go` | Serves the OpenAPI document |
| `pkg/jsplugin/routing.go` | `/docs` is a console page plugins may not claim |
| `router/api-router.go`, `middleware/access_token_routes.go` | The `/api/essera/openapi.json` route, browser sessions only |
| `web/src/hooks/use-sidebar-data.ts` | The API Docs entry on a managed gateway |
| `web/src/routeTree.gen.ts` | The generated `/docs` route |
| `web/package.json`, `web/bun.lock`, `THIRD-PARTY-LICENSES.md` | `@scalar/api-reference-react` 0.9.88 (MIT) |
| `.github/workflows/backend-pr-validation.yml` | Lints the OpenAPI document |
## 2026-11 — The Essera design (phase A: foundation, shell and landing)

The web UI takes the look of the Essera designs. Pages are restyled one by one in later changes; this one sets what every page inherits.

- **Tokens:** the emerald-on-slate palette in Light and Dark replaces new-api's in the default theme (`web/src/styles/theme.css`), with the designs' radius scale (4, 6, 8, 12, 16 and 24px). Plus Jakarta Sans is the interface font and JetBrains Mono the font of figures, prices, IDs and code, both self-hosted (`@fontsource-variable`, OFL-1.1).
- **Figures:** the `num` utility (mono, tabular, slashed zero, tight) and `NumberValue` (`web/src/features/essera/brand/`), which sets a figure's unit in the emerald accent; the dashboard's stat cards use it.
- **Theme:** Light or Dark, Light by default, for everyone; there is no System choice, and a saved System reads as Light. The top bar has a Light/Dark switch.
- **Managed gateway:**
  - the Essera logo (`EsseraLogo`, an emerald tile with a white "E" and the wordmark "ESSERA / AI Gateway", the Essera Operations Console's mark) in the top bar, the sign-in, the landing and the footer, and `public/essera-favicon.svg` as the favicon, unless `ESSERA_LOGO` names one;
  - the footer shows no new-api tagline; the AGPLv3 §7(b) attribution from `NOTICE` and its link to the new-api repository stay, introduced as one line "Includes open-source software (AGPL-3.0)";
  - no Theme Settings panel (presets, font, radius, density, sidebar style, layout, content width): the design's defaults apply, whatever a browser saved;
  - English only: no language switcher in the top bar, the public header, the setup wizard or the profile; the interface is put in English whatever the browser or a saved preference says, and only the English locale is loaded once the browser knows the gateway is managed;
  - the top bar and sidebar of the designs (56px bar with the managed pill, 240px bordered sidebar, section labels, the emerald active entry); Home is the Overview for someone signed in; the Playground's section is "Explore";
  - the home page is the Essera landing (`web/src/features/essera/landing/`): the hero ("One gateway for every model your teams use") with a sample request in each API format the gateway serves, the figures section (models available and model families counted live from the snapshot, 2 API formats, per-account controls), how it works, and the Console callout. It shows no latency, uptime, volume or region figure, and no third-party chat clients.
- **Translations:** from this change on, new interface strings are added in English only (`web/src/i18n/locales/en.json`). The other locale files stay for upstream merges; a managed gateway does not load them, and elsewhere a missing string falls back to English. `bun run i18n:sync` would copy English into them, so it is not run for Essera strings.

## 2026-11 — The Essera design (phase B: the signed-in pages)

Every signed-in page takes its design, with only real data: widgets of the designs that the Gateway has no data for (compliance badges, latency, SLA, regions, context windows, invented capabilities) are left out. Behaviour and API calls are unchanged.

| File | Change |
| --- | --- |
| `web/src/components/layout/components/section-page-layout.tsx` | The designs' page header: a 24px title, an optional description, and the page padding |
| `web/src/components/ui/table.tsx`, `web/src/components/data-table/core/data-table-view.tsx`, `core/pagination.tsx`, `core/column-pinning.ts`, `layout/data-table-page.tsx` | Tables on a card (12px radius, card shadow), 13px cells, 12px semibold headers, mono cells keep their font; on desktop the pagination sits inside the card, total on the left, and the card is only as tall as its rows; pinned cells on the card surface |
| `web/src/components/status-badge.tsx` | A badge is a pill with a tinted background and border in its own colour |
| `web/src/components/ui/empty.tsx` | Empty states have an emerald icon tile and a bold title |
| `web/src/features/keys/index.tsx`, `components/api-keys-cells.tsx` | API Keys: a description; the masked key in mono |
| `web/src/features/usage-logs/index.tsx`, `components/columns/common-logs-columns.tsx`, `components/model-badge.tsx`, `components/log-cost-display.tsx` | Usage Logs: a description; time on two mono lines with a pill type tag; mono model, tokens and cost; column widths that fit 1366px (Details was cut off) |
| `web/src/features/usage-logs/audit/index.tsx`, `components/audit-log-columns.tsx` | Audit Logs: a description; mono time, IP, method, route and status; column widths that fit 1366px |
| `web/src/features/dashboard/components/overview/overview-dashboard.tsx`, `summary-cards.tsx`, `ui/panel-wrapper.tsx` | Overview: on a managed gateway the setup guide is collapsed behind a "Setup guide" button; the designs' cards; content panels in one row of equal height |
| `web/src/features/dashboard/index.tsx`, `components/models/log-stat-cards.tsx`, `model-charts.tsx`, `consumption-distribution-chart.tsx`, `components/users/user-charts.tsx`, `lib/charts.ts` | Dashboard: one card per figure, the last highlighted; tabs with an emerald active edge; the designs' series colours and chart theme (mono axes and legend, dashed grid) |
| `web/src/features/profile/index.tsx`, `components/profile-header.tsx`, `components/sidebar-modules-card.tsx` | Profile: round avatar, the person's Gateway role on a managed gateway, figures with icon tiles; the sidebar settings at full width in two columns (the empty left column is gone) |
| `web/src/features/security/index.tsx`, `components/login-sessions-card.tsx`, `components/login-session-item.tsx` | Security & Access: a description, the sessions card at the page's width, the Current pill, mono IP and method, an outlined Revoke |
| `web/src/features/playground/index.tsx`, `components/chat/playground-empty-state.tsx`, `components/input/playground-input*.tsx` | Playground: the page header, the chat framed in a card, the starter cards with a description, the composer card with a mono model chip and the primary Send; Attach and the hidden Search unchanged |
| `web/src/features/pricing/index.tsx`, `components/pricing-toolbar.tsx`, `components/model-card.tsx` | Model Square: a left-aligned header with an "N models" pill, search in the toolbar card; on a managed gateway each model is an `EsseraModelCard` |
| `web/src/features/auth/sign-in/index.tsx` | On a managed gateway the Essera form carries its own heading |
| `web/src/features/errors/*.tsx` | The designs' error page (404, 401, 403, 500, 503): mono status, Overview or Home, Model Square and Go Back; on a managed gateway no link to new-api's issue tracker; the 503 page's inert "Learn more" is gone |

New Essera files: `web/src/features/essera/brand/chart-theme.ts`, `web/src/features/essera/error-page.tsx`, `web/src/features/essera/model-square-card.tsx`. Essera's own sign-in (8 code boxes; a complete code is sent once, and Verify is disabled while it is checked), key-created dialog, Users page and API Docs page (Scalar themed to the tokens, a View API Keys link) are restyled in place.

## 2026-11 — A key's state from the Console, and the client address behind Cloudflare

- **`essera/keys` (`Project`):** every applied configuration, and the master's start-up, brings the token row of each key not deleted on the Gateway to what relay makes of it: active while the snapshot publishes it, expired once its expiry has passed, and revoked (token status 5, `keys.TokenStatusRevoked`) once the snapshot no longer publishes it. The expiry the snapshot publishes becomes the row's. A key the Console has not published yet keeps its row for 10 minutes, so a version written before the Console heard of it revokes nothing; `essera_keys.published_at` records the first version that listed it. The snapshot lists active keys only and carries no revocation time or reason, so neither is shown.
- **API keys page** in managed mode (`web/src/features/essera/key-status.ts`): a key reads Active, Expired or Revoked, filters by those states, and an active key whose expiry has passed since the last version reads Expired.
- **`essera/clientip`:** with `ESSERA_CLIENT_IP_HEADER` set (`CF-Connecting-IP` behind Cloudflare), a request whose peer is a trusted proxy (`TRUSTED_PROXIES`) and that carries one valid address in that header is served as coming from that address, so login sessions, audit, sign-in throttling and rate limits record the person rather than the load balancer or a Cloudflare edge. The header from any other peer is ignored. Unset, nothing changes.

| File | Change |
| --- | --- |
| `controller/token.go` | On a managed gateway, `PUT /api/token` is refused (409) in the handler too, so a key the Console revoked or that expired is never enabled again |
| `main.go` | Serves through `essera/clientip` |
| `web/src/features/keys/components/api-keys-columns.tsx`, `web/src/features/keys/components/api-keys-table.tsx`, `web/src/routes/_authenticated/keys/index.tsx`, `web/src/i18n/locales/en.json` | A managed key's state and its filter |

## 2026-11 — Open-source notices page

Essera rewrote the design and frontend, so a managed gateway's footer no longer carries the new-api attribution itself. It reads "© <year> <system name> · Open-source notices", and the link opens the public page `/legal` (`web/src/features/essera/legal/open-source-notices.tsx`, route `web/src/routes/legal.tsx`), which shows:

- that the service includes software licensed under the AGPL-3.0, with a link to its full text;
- the AGPLv3 §7(b) attribution from `NOTICE` verbatim, "Frontend design and development by New API contributors.", with the visible link to https://github.com/QuantumNous/new-api;
- the §7(c) change marking: this version has been modified by Essera, its design, frontend and integrations substantially rewritten;
- a summary of the third-party notices in `NOTICE` and `THIRD-PARTY-LICENSES.md`: the dependency licenses, the OFL-1.1 fonts and the Apache-2.0 NOTICE entries.

`/legal` is not a managed closed path, so guests reach it. A self-hosted gateway's footer keeps the attribution as before. `NOTICE` is unchanged.

## 2026-11 — The Essera design (closer to the Stitch screens)

A side-by-side pass against the client's Stitch screens fixed what still differed:

- **Shell:** the sidebar takes the designs' 12px entries (30px tall, in groups 24px apart) and the Playground's section is "Chat" again, as every screen shows; the top bar's search is the 30px field with 12px text and a white ⌘ K chip, the avatar is 28px with a divider before it; page titles are 20px with a 12px description, and pages have 24px padding.
- **Tables:** status pills keep their own 11px type inside tables; the filters are 30px with 12px text; the facet button is a solid "+ Status"; "View" is a quiet text button; the pager is 12px with ghost arrows and a 24px current page.
- **Overview:** the sparklines are smooth curves with the designs' glow; the spend limit's month figures sit in one box at the bottom of the panel.
- **Dashboard:** every figure card has its tinted icon tile; the section tabs are 12px.
- **Usage and Audit Logs:** 12px filters, a chosen date range in mono, the model as plain mono text after a framed provider icon; on Audit Logs the filters and Reset, Search and View share one row, the headers are 11px uppercase, the result pill has a dot and "Details" is an emerald link.
- **Copy:** API Keys and Audit Logs take the designs' descriptions; Common Logs and Users have none, as in the designs.
- **Users:** a 36px Add User button.
- **Profile:** a 64px avatar, the role as a square tag and the user ID as a link-coloured label; the sidebar settings are the design's tinted panels with plain switch lists.
- **Model Square:** someone signed in on a managed gateway sees it in the console shell, with the console's 20px title and the line "AWS Bedrock models on this Gateway. Prices in USD per 1M tokens."
- **Landing:** the links sit in the middle of the floating bar, the hero text is slate-600, and "Three steps to get started" has its subtitle.

## 2026-11 — Panels that said nothing

- **Dashboard:** the Flow tab appears only once there are records to draw, since it reads the same usage as the model charts and otherwise stands empty.
- **API Keys:** the page carries no description; it repeated the title.
- **Security & Access:** the sessions card no longer sits under a heading repeating the page title.

## 2026-11 — The API tab describes what Bedrock accepts

- **Supported parameters:** the chat, reasoning and embedding tables list only the parameters the Bedrock adaptor sends on. Converse carries `maxTokens`, `temperature`, `topP`, `stopSequences` and a tool config, so `frequency_penalty`, `presence_penalty`, `seed`, `n`, `logprobs`, `top_logprobs`, `logit_bias`, `response_format` and `user` are no longer shown as supported.
- **Authentication:** the note names the API Keys page and the Console, which decide what a key may call. This gateway has no Tokens page, model groups or per-key IP scoping.
- **Dashboard:** on a managed gateway the Flow tab is gone; the gateway keeps no new-api flow data, so it could only stand empty.
- **Playground:** it asks `/api/user/models?modality=text`, and a managed gateway then lists only text models, so no embedding model is offered to a chat that cannot use it.

## 2026-11 — English and Chinese

A managed gateway offers two interface languages, English (the default) and Simplified Chinese, where it was English only. The other locales stay in the repository for upstream merges and are neither loaded nor offered.

| File | Change |
| --- | --- |
| `web/src/components/language-switcher.tsx` | On a managed gateway the language menu offers English and 中文 only, as a button the size of the Light/Dark switch next to it in the top bar and the public header; the choice stays in the browser (`i18nextLng`), not on the account |
| `web/src/i18n/config.ts`, `web/src/features/essera/language.ts`, `web/src/lib/status-query.ts` | A managed gateway loads the English and Chinese locales; a saved choice of either stays, anything else (another locale, or the browser's language on a first visit) reads English |
| `web/src/features/profile/index.tsx`, `web/src/features/auth/hooks/use-auth-redirect.ts` | Comments only: the language is the browser's choice, not the account's |
| `web/src/i18n/locales/en.json`, `web/src/i18n/locales/zh.json` | 89 interface strings that had no Chinese now have it (31 of them sat outside `en.json`'s `translation` block and are moved into it), with the gateway messages that reach the console and the usage logs; the Console is "Essera 运营控制台" throughout |
| `web/src/features/essera/legal/open-source-notices.tsx` | The AGPLv3 §7(b) sentence "Frontend design and development by New API contributors." stays in English in every language; in Chinese a gloss follows it |
| `web/src/styles/theme.css` | The interface and figure fonts fall back to the Chinese system fonts (PingFang SC, Microsoft YaHei, Noto Sans SC) |
| `web/src/features/dashboard/index.tsx` | A duplicate import removed |
| `web/scripts/essera-zh-gaps.mjs` | Lists the strings the Chinese locale lacks: `en.json` keys, `t('…')` keys and `labelKey`-style constants in `src/` (`node scripts/essera-zh-gaps.mjs`, exits 1 on a gap) |

- **Translations:** this replaces the English-only rule of phase A. A new interface string goes into `en.json` and `zh.json` together; the other locales still fall back to English. Product and protocol names stay as they are (Essera, AI Gateway, AWS Bedrock, OpenAI, Anthropic, model IDs, API), and so do the API format tabs of the landing's sample request (Chat, Responses, Messages), the copyright and license notices on `/legal`, and the font and license names.
- **Sidebar, collapsed:** the groups drop their 14px side padding in the 44px icon rail, so the 32px icon buttons sit centred, and the gaps between groups shrink.

## Parameters per model (2026-11)

The Playground's parameter panel and the Model Square's "Supported parameters" table follow what each model accepts through the Gateway, measured against Bedrock in eu-west-1 (`essera/modelparams`; refresh it when the catalog grows, a model missing from it is offered `max_tokens` and `stream` only). The relay is unchanged: an API caller's parameters still reach Bedrock, which refuses the ones a model rejects.

| File | Change |
| --- | --- |
| `essera/modelparams/` | The per-model table: temperature, top_p (and whether only one of them per request), stop, reasoning_effort for chat models; input, dimensions, encoding_format for embedding models |
| `controller/essera_pages.go` | `/api/pricing` on a managed gateway carries each model's `supported_parameters` and `sampling_exclusive` |
| `web/src/features/playground/index.tsx`, `components/input/playground-input.tsx`, `playground-input-tools.tsx`, `playground-parameter-panel.tsx`, `lib/parameters/` | Only the selected model's parameters are shown and sent; on a model that takes one sampling control, enabling one turns the other off, with a hint; frequency penalty, presence penalty and seed are gone (Bedrock never sends them) |
| `web/src/features/pricing/lib/mock-stats.ts`, `components/model-details-api.tsx`, `types.ts` | The API tab lists the model's own parameters |

## Claude reasoning on Bedrock ids (2026-11)

The OpenAI-to-Claude converter now recognises Bedrock's Claude ids (`anthropic.claude-*`, and the `eu.`, `global.` and other profile ids), so `reasoning_effort` takes the form each model accepts, as checked against Bedrock in eu-west-1: adaptive thinking with `output_config.effort` from Opus 4.6 and Sonnet 4.6 on (the only form Fable 5, Haiku 5.5, Opus 4.7 and later and Sonnet 5 and later accept), and a thinking budget on Haiku 4.5 and Opus 4.5 (Opus 4.5 with the effort as well). Before, every Claude model got a budget, which the newer ones refuse.

| File | Change |
| --- | --- |
| `relaykit/relayconvert/reasoning/essera_bedrock.go` | Bedrock id to Anthropic model name |
| `relaykit/relayconvert/reasoning/claude.go`, `suffix.go` | The capability table and the known-model check read Bedrock ids |
| `relaykit/relayconvert/internal/shared/claude/reasoning.go` | On models that refuse sampling controls, a temperature, top_p or top_k the caller sent is no longer dropped; Bedrock refuses it |
| `essera/modelparams/` | The Claude models from Opus 4.7 on list `reasoning_effort` |

## Tools in the supported parameters (2026-11)

Every chat model in `essera/modelparams` lists `tools` and `tool_choice`, measured with one Converse call per model and `toolChoice` mode on 2026-11-23. `/api/pricing` carries the `tool_choice` values each model accepts (`tool_choices`): Claude Fable 5.1 and 5.2, Opus 5.5 and Sonnet 5.5 take `auto` and `none` only; Mistral Large and Pixtral Large cannot be made to call a tool by name. The Model Square's `tool_choice` row shows those values (`web/src/features/pricing/lib/mock-stats.ts`, `types.ts`).

## Bedrock in us-east-1 (2026-11)

The Bedrock provider moves to us-east-1. Every model goes through the region's own geographic inference profile (`us.` there), and none through `global.`: Claude Fable 5, 5.1 and 5.2 no longer have a global-only exception. Titan Text Embeddings G1 (`amazon.titan-embed-text-v1`, `amazon.titan-embed-g1-text-02`) answers on `/v1/embeddings`.

| File | Change |
| --- | --- |
| `relay/channel/aws/essera_runtime.go` | The global-profile allow-list is gone |
| `relay/channel/aws/constants.go` | The models us-east-1 serves only through `us.` |
| `relay/channel/aws/essera_embedding.go` | Titan Text Embeddings G1, at its 1536 dimensions only |
| `essera/apidocs/` | Requests are processed in us-east-1 |

## us-east-1 models: parameters and reasoning (2026-11)

`essera/modelparams` lists the parameters of the models us-east-1 added, measured with one Converse call per parameter on 2026-11-23: GPT-5.4 to GPT-6.2, Kimi K3 and Grok refuse temperature, top_p and stop; DeepSeek V3.2, GLM 4.7 and 5, Kimi K2.5 and K2 Thinking, Qwen3 Coder Next and Mistral Large 3 refuse stop; Writer Palmyra Vision refuses tools; Mistral Small cannot be made to call a tool by name. `reasoning_effort` reaches GPT (gpt-oss included) and Kimi K3 as the Responses API's `reasoning.effort`, since GPT-5.6 and later refuse `reasoning_effort` (`relay/channel/aws/essera_converse.go`).

## Rerank, Stability AI image edits and Nova Multimodal Embeddings on Bedrock (2026-11)

Three more kinds of us-east-1 model answer through the Bedrock adaptor, each billed in the unit AWS bills, from what Bedrock answered:

- **Rerank** (`/v1/rerank`, Jina/Cohere format): Cohere Rerank 3.5 (`cohere.rerank-v3-5:0`), up to 1000 documents (text, or `{"text": ...}`) of any length. Bedrock reports no usage, so the Gateway counts the search units AWS bills, as CloudWatch `SearchUnits` showed them: each document, with the query, is split into chunks of 500 tokens of Cohere's rerank tokenizer, and 100 chunks of a request are one search unit, at least one (`essera/rerankunits`). They are reported with modality `rerank`. The tokenizer reproduces Hugging Face tokenizers' encoding of Cohere's `rerank-v3.5.json` exactly (Unigram, SentencePiece's precompiled normalizer, Unicode 17 grapheme clusters); that file is not in the repository: the Gateway reads it once from Cohere's public URL (or `ESSERA_RERANK_TOKENIZER`, a URL or a file) and accepts only the file whose SHA-256 it was checked against. While it cannot be read, rerank is answered 503 before Bedrock is called, so no rerank goes uncounted. The Console's cost reconciliation still compares CloudWatch `SearchUnits` with the units reported. `return_documents` is answered from the request; results come best first.
- **Image edits** (`/v1/images/edits`, multipart or JSON): Stability AI's image services, served in us-east-1 only through `us.`: fast, conservative and creative upscale, inpaint, outpaint, erase object, remove background, search and replace, search and recolor, control sketch, control structure, style guide and style transfer (whose two images are the first and second `image`). A service's own fields (`negative_prompt`, `seed`, `grow_mask`, `creativity`, `left`/`right`/`up`/`down`, `search_prompt`, `select_prompt`, `control_strength`, `style_preset`, `aspect_ratio`, `fidelity`, `composition_fidelity`, `style_strength`, `change_strength`, `output_format`) are sent along; images must be inline. One image per request (`n` 1), returned as `b64_json`; the images Bedrock returned are reported as generated units. `/v1/images/generations` stays closed: us-east-1 offers no text-to-image model.
- **Nova Multimodal Embeddings** (`amazon.nova-2-multimodal-embeddings-v1:0`) on `/v1/embeddings`: a text, or an image data URL (png, jpeg, gif, webp) embedded as a standard image; `dimensions` is the embedding dimension. Text tokens come from Bedrock's input-token header; an image has none and is reported as an input image. An embeddings request for which Bedrock reported a count is no longer topped up with new-api's estimate when the count is zero.
- **Model Square:** rerank models list `query`, `documents`, `top_n` and `return_documents`; image models `prompt`, `image` and `mask` (`essera/modelparams`).

| File | Change |
| --- | --- |
| `relay/channel/aws/essera_rerank.go`, `essera_image.go` (new), `essera_embedding.go` | The three request formats |
| `relay/channel/aws/adaptor.go`, `essera_runtime.go` | Their routes and the units recorded |
| `relay/channel/aws/constants.go` | Stability AI's image services through `us.` |
| `essera/metering`, `essera/usage` | `Generated` units; modality `rerank` |
| `essera/rerankunits` (new) | Cohere's rerank tokenizer and the search units of a request |
| `essera/managed` | API keys may POST to `/v1/rerank` and `/v1/images/edits` |

## Amazon Nova Sonic through the Realtime API (2026-11)

A person's API key may open the Realtime WebSocket (`GET /v1/realtime?model=…`) for Amazon Nova 2 Sonic (`amazon.nova-2-sonic-v1:0`) and Nova 2.5 Sonic (`amazon.nova-2-5-sonic`); this replaces "realtime" in the routes refused above. The Gateway bridges the OpenAI Realtime events to Bedrock's bidirectional stream (`InvokeModelWithBidirectionalStream`): `session.update` before the first audio or item (instructions, voice, tools, temperature, `max_response_output_tokens`; pcm16 at 24 kHz only), audio in with `input_audio_buffer.append`, text in and function call outputs with `conversation.item.create`, and back speech detection, the person's transcript, the answer's audio and transcript, and function calls as Realtime server events. Nova Sonic detects turns itself: `response.create`, `commit` and `response.cancel` change nothing. Bedrock signs every event of the stream with SigV4, so a channel keyed by a Bedrock API key calls it with the Gateway's own role on a managed gateway. A session is one usage event (`modality` `audio`) carrying the tokens Bedrock reports it billed, speech and text apart: `input_units` and `output_units` are text tokens, `speech_input_units` and `speech_output_units` speech tokens; the monthly token limit counts all four. A failed session is not retried on another channel and still reports its tokens.

| File | Change |
| --- | --- |
| `relay/channel/aws/essera_sonic.go` (new) | The Realtime bridge to Nova Sonic and its metering |
| `relay/channel/aws/adaptor.go` | Realtime requests go to the bridge |
| `essera/managed/managed.go` | `GET /v1/realtime` is served to API keys |
| `essera/metering`, `essera/usage` | Speech tokens apart from text; a Realtime session is `audio`, measured in tokens |
| `essera/awsx` | The task role's credentials provider |
| `essera/apidocs/` | A Sonic model is never the chat example |
| `web/src/features/essera/model-square-format.ts` | Speech input and output prices and charges are named |

## Every unit the Console measured, wherever usage is shown (2026-11)

The Console's usage reads carry `units`, every unit it measured by the name its prices give the unit (`input_tokens`, `cache_read_tokens`, `images`, `search_units`, `input_texts`, `input_video_seconds`, …). A managed gateway shows them: the dashboard's Cache Read and Cache Write cards read the cache tokens of the Console's series (they were always 0), Total Tokens counts speech tokens too, and each other unit measured in the window has a card of its own; a usage log row shows its other units under its tokens (or in their place), and its details list every unit; the account summary names this month's units besides tokens. The Model Square and the charges name search units, text input and video and audio input instead of showing their keys; `web/src/features/essera/model-square-format.ts` labels every unit the Console prices.

| File | Change |
| --- | --- |
| `essera/consoleapi` | `Measured`: the units of a request or a total, and `Tokens()` from them |
| `controller/essera_pages.go` | The series carries the cache tokens and the units; a log row's and the account's units |
| `web/src/features/essera/model-square-format.ts`, `measured-units.tsx` (new) | One place for unit labels; a unit's quantity; a request's units |
| `web/src/features/dashboard/components/models/log-stat-cards.tsx`, `lib/stats.ts`, `types.ts` | A card for each other unit measured in the window |
| `web/src/features/usage-logs/components/columns/common-logs-columns.tsx`, `components/common-log-mobile-card.tsx`, `components/dialogs/details-dialog.tsx`, `types.ts` | A request's units in its row and its details |
| `web/src/features/essera/account-summary.ts`, `types.ts` | This month's units besides tokens |
| `web/src/features/essera/model-square-card.tsx` | A card's prices sit right under the model name; only the measurements and Details stay at the bottom of a card stretched to its row |

## Prompt caching from OpenAI requests, Stability AI fields, Nova Sonic usage per answer (2026-11)

- **Prompt caching on `/v1/chat/completions` for Claude:** a content part's `cache_control` (on a system, user or assistant text part, an image or a document), with its TTL, reaches the Anthropic Messages body Bedrock receives; it was dropped when the OpenAI message was parsed, so every call was billed as plain input. The caching the Console prices still decides what is sent (`withCaching`).
- **Image edits:** each Stability AI service is sent only the members it takes (fast upscale and remove background the image and `output_format` alone); an OpenAI edit's `prompt`, a mask or a parameter the service has no use for is left out instead of being refused by Bedrock.
- **Nova Sonic:** an answer's `response.done` waits (up to a second) for Bedrock's usage event that follows the answer, and its `usage` is every token Bedrock reported since the previous answer's, text and audio apart: the instructions and speech that led to it and the answer itself. Tokens reported later count in the next answer, so the answers add up to what the session is billed.

| File | Change |
| --- | --- |
| `relaykit/dto/openai_request.go` | `ParseContent` keeps each part's `cache_control` |
| `relaykit/relayconvert/internal/oai_chat/to_claude_messages_req.go` | A part's `cache_control` on its Claude block |
| `relay/channel/aws/essera_image.go` | The members each Stability AI service takes |
| `relay/channel/aws/essera_sonic.go` | `response.done` after the answer's usage |

## Model availability (2026-11)

- **Playground history:** a reply that failed is shown as an error but never sent back to a model as an assistant turn, and neither is the prompt it failed to answer, so the next request carries only the exchanges a model answered. Regenerating the failed reply sends its prompt again.
- **No retries of a model AWS cannot serve:** Bedrock's `ServiceUnavailableException` ("Bedrock is unable to process your request", 503 `service_unavailable`) is not retried by the AWS SDK on Claude's InvokeModel path, where it used to be called three times per attempt, and the relay retries it only when a channel the request has not tried yet serves the model (same group, same channel filters); otherwise the client gets the error after one attempt. Throttling, timeouts and other 5xx keep their retries.
- **Temporarily unavailable models (`essera/availability`):** each instance notes, per model, the attempts that failed with that error since the model's last success. Two of them within ten minutes mark the model for five minutes after the last; a success clears it, other failures neither count nor clear. Requests are still sent to Bedrock. The managed `/api/pricing` gives a marked model `temporarily_unavailable: true`; the Model Square card and details show "Temporarily unavailable at AWS", and the Playground's model picker shows it under the model's name. The model stays listed and selectable.

| File | Change |
| --- | --- |
| `web/src/features/playground/lib/streaming/payload-builder.ts` | A failed exchange is left out of `messages` |
| `relay/channel/aws/relay-aws.go`, `essera_runtime.go` | The SDK client's retryer leaves out `ServiceUnavailableException` |
| `service/relay_error.go` | The retry decision stops on that error when no untried channel serves the model |
| `model/essera_channel_candidates.go` (new) | `HasUntriedChannel`, from the channel cache or the abilities table |
| `controller/relay.go` | Each attempt's outcome reaches `essera/availability` |
| `controller/essera_pages.go` | `temporarily_unavailable` on the Model Square's models |
| `web/src/features/essera/model-availability.ts`, `model-unavailable-badge.tsx` (new), `model-square-card.tsx`, `model-square-format.ts`, `web/src/features/pricing/components/model-details.tsx`, `hooks/use-pricing-data.ts`, `types.ts` | The note on the card and in the details |
| `web/src/components/model-group-selector.tsx`, `web/src/features/playground/index.tsx`, `types.ts` | A model option's note in the Playground's picker |
| `web/src/i18n/locales/*.json` | The note's texts |

## Dashboard amounts and Nova Sonic without audio (2026-11)

- **Micro amounts:** the Quota Distribution chart (tooltip, total and bar heights) and the Total Quota card show an amount below one cent with up to six decimals, as the Console's ledger does ($0.000209, not $0.0002 or $0.0000; a window of $0.0008 totals $0.0008, not $0.01); larger amounts keep their decimals. Bars are no longer rounded to four decimals, so a column of micro amounts keeps its share of the height.
- **The grey column:** VChart marks the hovered column of a bar or area chart with a grey rectangle as tall as the y-axis, which over a column of micro amounts read as a tall grey bar; it is now a dashed line.
- **Nova Sonic needs audio:** text items sent on `/v1/realtime` before the session's first audio are kept and passed on with that audio, instead of opening Bedrock's session; a `response.create` before any audio is answered with a Realtime `error` (`audio_required`) and Bedrock is not called, so nothing is billed. Bedrock used to bill the prompt and then refuse it ("must have at least one audio content"). The API Docs say so, in English and Chinese.

| File | Change |
| --- | --- |
| `web/src/features/essera/money.ts` (new) | The decimals of a micro amount |
| `web/src/features/dashboard/lib/charts.ts`, `components/models/log-stat-cards.tsx` | Micro amounts; the hovered column's line |
| `web/src/features/essera/__tests__/appearance.test.tsx` | Home stays on the landing for someone signed in, as the top nav has since "Home links to the landing page" |
| `relay/channel/aws/essera_sonic.go` | Text waits for audio; `audio_required` |
| `essera/apidocs/openapi.yaml`, `openapi.zh.yaml` | `/v1/realtime` needs audio |

## Probes of rerank and embedding models, "No requests yet", Nova Sonic sessions without audio (2026-11)

- **Probes of every kind the Console can measure cheaply:** `POST /internal/essera/v1/probes` takes `modality` `rerank` as well as `text` and `embedding`. A rerank model is asked to rank one word against one short document (one search unit); an embedding model embeds one word, as before (TwelveLabs Marengo through its synchronous text embedding, one text). The answer carries, besides the tokens, `generated_units` (a rerank's search units) and `input_text_units` (the texts Marengo bills per request), read from what the adaptor metered, so the Console prices the probe at the units AWS bills. Such probes report latency but no time to first token. Image and audio models are not probed: a probe would cost an image or need speech.
- **"No requests yet":** the managed `/api/pricing` says `metrics_available: true` whenever the Console answered the person's metrics, even with none, rather than only when it gave some. A signed-in person then sees "No requests yet" on the card and in the details of a model the Console has no figures for; a guest, or anyone while the Console does not answer, still sees nothing.
- **Nova Sonic sessions without audio:** a Realtime session that ended without ever calling Bedrock (one refused with `audio_required`, or closed before any audio) is no request to the provider: no usage event is sent, as for a request that reached no channel, and its request reservation is given back. It used to be reported as a succeeded request with no units. A session that opened Bedrock's stream is reported as before.

| File | Change |
| --- | --- |
| `essera/probes/probes.go`, `controller/essera.go` | The rerank probe; the units a probe billed |
| `controller/essera_metrics.go`, `controller/essera_pages.go` | `metrics_available` is whether the Console answered |
| `web/src/features/essera/model-metrics.tsx`, `model-square-card.tsx`, `model-square-format.ts`, `web/src/features/pricing/components/model-details.tsx`, `hooks/use-pricing-data.ts` | "No requests yet" |
| `web/src/i18n/locales/*.json` | Its text |
| `relay/channel/aws/essera_sonic.go`, `essera/usage/usage.go` | A session that never called Bedrock is not reported |
| `essera/apidocs/openapi.yaml`, `openapi.zh.yaml` | Such a session is not counted as a request |

## Units of providers other than Bedrock (2026-12)

- **OpenAI, Anthropic and every adapter other than AWS:** a request settled through `service.PostTextConsumeQuota` now reports to the Console the units the provider settled, split as Bedrock's are: uncached input, prompt-cache reads, cache writes with the 5-minute TTL and with the 1-hour TTL, and output. Until now only the AWS adapter recorded them; any other adapter's usage event carried only the prompt and completion tokens, so OpenAI's cached input was billed as plain input and Anthropic's cache reads and writes were not billed at all. OpenAI counts its cached tokens inside the prompt and Anthropic outside it; `metering.Settled` reads each by its semantic. Units the AWS adapter recorded stand. OpenAI's cache writes kept 12 hours are reported as the long-lived writes (`cache_write_1h_units`) and its 30-minute ones as the short-lived (`cache_write_units`), since OpenAI prices them apart.

| File | Change |
| --- | --- |
| `essera/metering/metering.go`, `metering_test.go` | `Settled`: the units of an adapter that measured none; OpenAI's 12-hour cache writes |
| `service/text_quota.go` | Calls it when a text request settles |

## Anthropic kept to US inference; the API docs name every provider (2026-12)

- **US-only inference for Anthropic:** Anthropic runs a request in any geography unless it names `inference_geo: "us"`. A provider the Console places in a US region (`us-*`) now has its channel send `inference_geo: "us"` on every request (the channel's parameter override), as Bedrock in us-east-1 keeps to the US; another region clears it. Anthropic bills US-only inference at 1.1x, which the Console's cost rates carry.
- **API docs:** the introduction no longer says every model runs on Bedrock; every model runs in the US, on Bedrock in us-east-1 or with OpenAI and Anthropic directly, each kept to its US infrastructure.

| File | Change |
| --- | --- |
| `essera/configsync/channels.go`, `configsync_test.go` | `inference_geo: "us"` for Anthropic in a US region |
| `essera/apidocs/openapi.yaml`, `openapi.zh.yaml` | Where models run |

## Claude's cache in OpenAI-format answers; GPT-6.2's parameters (2026-12)

- **Claude answered in OpenAI's format:** the usage new-api rebuilds from Claude's carries the uncached input in the prompt tokens and the whole prompt, cache included, in `input_tokens`. `metering.FromUsage` took the larger of the two, so a cached Claude request through `/v1/chat/completions` reported its cache twice, as input and as cache reads or writes. Under Anthropic's semantic the prompt tokens are now the input whenever they are there.
- **GPT-6.2 Astra and Sol:** OpenAI rejects `max_tokens` for them and takes no sampling parameters; new-api's table of OpenAI chat capabilities did not know them, so a request with `max_tokens` failed with 400. They now take `max_completion_tokens`, the developer role and no `temperature`, `top_p` or logprobs, as GPT-6 Astra and GPT-6.1 Sol do.

| File | Change |
| --- | --- |
| `essera/metering/metering.go`, `metering_test.go` | The uncached input of Claude's usage in OpenAI's format |
| `relaykit/dto/openai_request.go`, `openai_request_zero_value_test.go` | GPT-6.2 Astra and Sol |

## Model sync for OpenAI and Anthropic; their parameters (2026-12)

- **Model list for the Console:** `GET /internal/essera/v1/providers/:key/models` (the Console's identity only) answers the models the provider offers our key, as its own API lists them, through the channel's key (new-api's upstream model list, `bridge.ListChannelModels`). The Console syncs OpenAI's and Anthropic's catalog with it every hour, as it syncs Bedrock with AWS. A provider that does not answer is a 502 with a plain message; its own error stays in the Gateway's log.
- **Parameters of the direct models:** `essera/modelparams` lists what each OpenAI and Anthropic model accepts through the US endpoints, as measured on 2026-12-01. OpenAI's reasoning models take no `stop`; GPT-6 and GPT-5.6 take no function tools on `/v1/chat/completions` (OpenAI asks for `/v1/responses`); Claude from Opus 4.7 on takes no sampling parameters; Claude 4.6 takes `temperature` or `top_p`, not both; Fable 5.1/5.2, Opus 5.5 and Sonnet 5.5 take only `auto` and `none` as `tool_choice`.
- **OpenAI sampling:** GPT-6 Sol and Luna sample only with an explicit `none` effort, as GPT-6.1 Terra does (by default OpenAI takes only temperature 1); o3 and later refuse `top_p` and logprobs as well as temperature. new-api's capability table now drops them for these models instead of passing them on to a 400.

| File | Change |
| --- | --- |
| `essera/bridge/api.go`, `tests.go`, `bridge_test.go`, `controller/essera.go` | The provider's model list |
| `essera/modelparams/modelparams.go`, `modelparams_test.go`, `controller/essera_pages_test.go` | OpenAI's and Anthropic's models |
| `relaykit/dto/openai_request.go`, `openai_request_zero_value_test.go`, `controller/channel_test_request_test.go` | GPT-6 Sol and Luna; o3's top_p |

## The Model Square without the console sidebar (2026-12)

- **Layout:** the Model Square keeps the public top navigation for everyone, signed in or not; a signed-in person no longer sees it inside the console shell with its sidebar.
- **Subtitle:** "AI models on this Gateway. Prices in USD per 1M tokens." replaces "AWS Bedrock models on this Gateway", now that OpenAI and Anthropic are served too.

| File | Change |
| --- | --- |
| `web/src/features/pricing/index.tsx`, `__tests__/layout.test.tsx` | The public layout for everyone; the subtitle |
| `web/src/i18n/locales/en.json`, `zh.json` | The subtitle |

## A customer's malformed request is no failure of the provider (2026-12)

- **Telemetry:** a request the provider refused as malformed (400, 413, 422) is the customer's own doing: it counts neither as a success nor as a failure in a provider's or model's availability, nor in a window's failed requests, as the Console's model metrics count it. A customer sending a parameter a model does not take could otherwise make the Console raise "OpenAI is down". 401, 403, 429, 5xx and timeouts still count as failures.

| File | Change |
| --- | --- |
| `essera/bridge/telemetry.go`, `bridge_test.go` | Availability and failed requests without the customer's malformed requests |

## A managed gateway initializes itself, with no root user (2026-12)

- **Setup:** new-api's setup wizard let whoever opened a fresh gateway first create its root user. A managed gateway now records itself initialized at start (self-use and demo modes off) and needs no root user, since the Console administers it; `/api/setup` (GET and POST) is closed and the `/setup` page redirects home.

| File | Change |
| --- | --- |
| `essera/bootstrap/bootstrap.go`, `bootstrap_test.go` | The setup record and options at start; `constant.Setup` on every node |
| `essera/managed/managed.go`, `managed_test.go` | `/api/setup` closed |
| `web/src/features/essera/menu.ts`, `__tests__/menu.test.ts`, `web/src/routes/__root.tsx` | `/setup` closed; no setup check on a managed gateway |

## A connection test asks a text model (2026-12)

- **Connection test:** the Console's "Run connection test" sent its chat request to the channel's first model, which on Bedrock can be a speech or embedding model that takes no chat request ("This action doesn't support the model that you provided"). It now asks an active text model of the provider from the Console's configuration, Amazon's own first on Bedrock (no Marketplace agreement).

| File | Change |
| --- | --- |
| `essera/bridge/tests.go`, `bridge_test.go` | `ConnectionTestModel`; the test passes it on |
| `controller/essera.go` | The channel test takes the model it is given |

## Each model once in the Model Square (2026-12)

- **Model Square:** a model two providers serve under keys of their own ("claude-fable-5" at Anthropic, "anthropic.claude-fable-5" on Bedrock) was listed twice. It is now listed once, by the first provider that offers it to the reader: two providers' models are the same model when they share a key or a display name, compared without case, hyphens or spacing ("GPT 5.4" and "GPT-5.4"). The landing page's model count counts them the same way.

| File | Change |
| --- | --- |
| `essera/snapshot/view.go`, `view_test.go` | `ModelSet`; `Catalog` counts with it |
| `controller/essera_pages.go`, `essera_pages_test.go` | The Model Square lists with it |

## Models by their public names (2026-12)

- **Public names:** a Bedrock model id names Bedrock: its inference profile's geography and the vendor before the first dot ("us.anthropic.claude-fable-5"). People now see and call each model by its public name, the id without them ("claude-fable-5", as Anthropic itself calls it; "nova-2-lite-v1:0"); a version's dot stays ("gpt-5.4", "llama3.1-70b"). The Model Square, `/v1/models`, the Playground's and API docs' model lists, usage logs and the dashboard show public names; answers name the model as the request did. Bedrock ids are still accepted.
- **Routing:** each projected channel also answers to its models' public names, mapped to their keys (new-api's model mapping). A public name is allowed on every entitled provider that serves the model under it, so "claude-fable-5" may go to Anthropic or to Bedrock by the channels' priority.
- **Billing:** usage is reported with the key of the provider that served the request (`usage.ModelKey`), so the Console prices it by that provider's rates; prompt caching is decided by the same key. A usage-log filter by a public name asks the Console for every key it stands for.

| File | Change |
| --- | --- |
| `essera/snapshot/names.go`, `names_test.go`, `view.go`, `snapshottest/sample.go` | `PublicName`, `ModelKey`, `ModelKeys`; `ModelSet` by public name |
| `essera/configsync/channels.go`, `configsync_test.go` | Public names and their mapping on each channel |
| `essera/policy/policy.go`, `policy_test.go` | Public names allowed |
| `essera/usage/usage.go`, `usage_test.go`, `relay/channel/aws/essera_caching.go`, `essera_marengo.go`, `essera_sonic.go` | The provider's key reported and priced |
| `essera/consoleapi/consoleapi.go`, `controller/essera_pages.go`, `controller/essera.go`, `essera_pages_test.go` | Public names on the pages; the usage filter by every key |
| `controller/model.go` | `/v1/models` lists public names only |
| `relay/channel/aws/relay-aws.go`, `essera_converse.go`, `adaptor.go` | Answers name the requested model |

## Providers projected again at start (2026-12)

- **Start-up:** the master projects the active version's providers into channels again when it starts, so a release that changes the projection (such as the public names above) applies at once instead of at the Console's next version.

| File | Change |
| --- | --- |
| `essera/configsync/apply.go`, `configsync_test.go`, `essera/essera.go` | `Reproject` on the master at start |

## No provider model id anywhere a person looks (2026-12)

- **Relay answers:** on a managed gateway every answer of a relay route (`/v1`, the Playground, the Gemini and Anthropic formats, embedding tasks) has each provider model id of the catalog, also behind a Bedrock geography, replaced with its public name (`middleware.EsseraPublicNames`, `snapshot.View.PublicNames`), whatever the provider or new-api put in the body or stream; such answers go without a Content-Length. Operators' pages are left as they are.
- **Named explicitly:** an answer names the model by its public name also when the request used a Bedrock id; so do Nova Sonic's session events (WebSocket, outside the writer) and an embedding task. The Model Square's prices and metrics name the public name.
- **Errors:** a provider's error has its model ids as public names and AWS resource names (ARNs, which carry the account) as "the model".
- **Model lists:** `/api/models` (new-api's lists by provider) is empty for a person; `/v1/models/{id}` answers only the caller's models, by public name, also when asked by a Bedrock id.

| File | Change |
| --- | --- |
| `middleware/essera_public_names.go`, `_test.go`, `router/relay-router.go` | The relay answer writer |
| `essera/snapshot/names.go`, `view.go`, `names_test.go` | `PublicNames` |
| `essera/providernames/providernames.go`, `_test.go` | Model ids and ARNs in errors |
| `relay/channel/aws/essera_caching.go`, `essera_sonic.go`, `essera/embeddingtasks/embeddingtasks.go` | Public names in answers, sessions and tasks |
| `controller/essera_pages.go`, `controller/essera.go`, `controller/model.go`, `essera_pages_test.go` | Prices and metrics; `/api/models`; `/v1/models/{id}` |

## Spend categories (2026-12)

- **Categories:** a customer's admin groups the customer's API keys into spend categories (a department, an AI agent, a project), each a name and a colour (one of ten, or any picked on a colour picker, kept as `#rrggbb`), kept by the Console. The admin adds, renames, recolours, archives and restores them on the new Spend Categories page; any person of the customer reads them.
- **Keys:** once the customer has an active category, every new key is made in one; the Gateway checks the choice against the Console's list and sends it with `credential.created`. A key keeps its category. Keys made before the categories are given one, once, by the admin.
- **Spend:** the usage logs show each request's category under its key and filter by category (or keys without one); the dashboard shows the spend by category over the chosen window, each category in its colour.

| File | Change |
| --- | --- |
| `essera/consoleapi/categories.go`, `consoleapi.go` | The Console's category, key and spend-by-category reads and changes; the usage filter by category |
| `essera/keys/keys.go`, `essera/records/records.go`, `middleware/essera_test.go` | A key's category: checked, stored and sent to the Console |
| `controller/essera_categories.go`, `controller/essera_pages.go`, `essera_pages_test.go` | `/api/essera/categories` pages; the category on usage logs |
| `controller/token.go`, `controller/essera.go` | A new key's `category_id`, and each key's category in the keys list |
| `router/api-router.go`, `middleware/access_token_routes.go`, `pkg/jsplugin/routing.go` | The category routes, browser sessions only; the page path reserved |
| `web/src/features/essera/categories/`, `lib/category-schema.ts`, `routes/_authenticated/spend-categories/`, `hooks/use-sidebar-view.ts` | The Spend Categories page and its menu entry |
| `web/src/features/essera/key-create-drawer.tsx`, `lib/key-schema.ts`, `api.ts`, `web/src/features/keys/` | The category of a new key; the category column of the keys table |
| `web/src/features/usage-logs/`, `routes/_authenticated/usage-logs/$section.tsx` | The category in the usage logs, and their filter by category |
| `web/src/features/dashboard/index.tsx` | Spend by category on the dashboard |
| `web/src/i18n/locales/*.json` | The pages' text in every language |
| `web/package.json`, `web/bun.lock`, `THIRD-PARTY-LICENSES.md` | `react-colorful` (MIT), the colour picker of a category, as a direct dependency |

## Public model catalog (2026-12)

- **Catalog:** `GET /api/essera/catalog` lists the models a guest sees in the Model Square, once each, by name and kind only (no key, provider or price), for Essera's public website, whose page reads it from a sandboxed frame; any page may read it, without cookies, and browsers keep it five minutes.

| File | Change |
| --- | --- |
| `controller/essera_catalog.go`, `essera_catalog_test.go` | The catalog |
| `router/api-router.go`, `router/access_token_scope_test.go` | The anonymous `/api/essera/catalog` route |

## Rate limits of their own for sessions and an admin's changes (2026-12)

- **Sessions:** renewing a session, which every page load does, and signing out no longer count against the 20 attempts in 20 minutes new-api gives an address for signing in: they have 300 of their own per address, so reloading pages, or an office behind one address, cannot lock people out of signing in.
- **An admin's changes** to people and spend categories count per person, 120 in 20 minutes, rather than per address among the sign-in attempts. `CRITICAL_RATE_LIMIT_ENABLE=false` turns both off too, and `CRITICAL_RATE_LIMIT_DURATION` sets their window.

| File | Change |
| --- | --- |
| `middleware/essera_rate_limit.go`, `_test.go` (new) | The two limits |
| `router/api-router.go`, `router/essera_rate_limit_test.go` (new) | `/api/user/auth/refresh`, `/api/user/auth/logout`, and the people and category changes take them |

## Billing page, confirmation of changes and the page policy (2026-12)

- **Billing page:** a customer's admin sees the funds the Console keeps for them on the new Billing page: what is left, the share used, the warnings sent, how to top up with which reference, and what was paid in. No payment link and no card field is on it. When 80% or more is used, or nothing is paid yet, a banner on every page tells the admin.
- **Low funds webhook:** the admin sets where their own system is told, renews its signing key (shown once) and removes it.
- **Confirmation:** a change on this page needs a sign-in less than 15 minutes old. An older session is asked for a new emailed code, or the password where the gateway signs in with one, for the session's own person only.
- **Page policy:** a managed gateway sends a strict Content-Security-Policy with its pages: scripts from the gateway only, no framing by other sites, connections to the gateway and to the Grafana Faro collector the pages already report errors to.

| File | Change |
| --- | --- |
| `essera/consoleapi/billing.go`, `controller/essera_billing.go`, `_test.go` (new) | `/api/essera/billing`, its entries and webhook, and `/api/essera/confirm` |
| `essera/identity/confirm.go` (new), `session.go`, `essera/records/records.go`, `controller/essera.go` | When a session was signed in, and its confirmation |
| `middleware/essera_document_policy.go`, `_test.go` (new), `router/web-router.go` | The page policy |
| `router/api-router.go`, `middleware/access_token_routes.go`, `pkg/jsplugin/routing.go` | The billing routes, browser sessions only; the page path reserved |
| `web/src/features/essera/billing/`, `routes/_authenticated/billing/` (new), `hooks/use-sidebar-view.ts`, `components/layout/components/authenticated-layout.tsx` | The page, its menu entry and the banner |
| `web/src/features/essera/no-eval.ts` (new), `web/src/main.tsx` | zod does not try to compile schemas, which the policy refuses |
| `web/src/features/essera/components/sign-in-code-step.tsx`, `web/src/i18n/locales/*.json` | The button's own text; the page's text in every language |
