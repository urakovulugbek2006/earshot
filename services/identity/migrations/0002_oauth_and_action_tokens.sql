-- Completes identity against docs/01-scope.md: one OAuth provider and
-- password reset / email verification. Plus the outbox every schema carries
-- (ADR-0007).

-- ── OAuth ────────────────────────────────────────────────────────────────
create table if not exists identity.oauth_identities (
  id               uuid primary key default gen_random_uuid(),
  user_id          uuid        not null references identity.users (id) on delete cascade,
  provider         text        not null check (provider in ('google')),
  provider_user_id text        not null,
  created_at       timestamptz not null default now()
);

-- Unique on the PROVIDER's id, not on user_id: one account may link several
-- providers later, and the thing that must never repeat is "this Google
-- account is already attached to someone".
create unique index if not exists oauth_provider_subject_uq
  on identity.oauth_identities (provider, provider_user_id);

create index if not exists oauth_user_idx
  on identity.oauth_identities (user_id);

-- ── verification and password reset ──────────────────────────────────────
-- One table, a purpose column, not two tables. The lifecycle is identical:
-- minted once, hashed, expires, single use. Two tables would duplicate the
-- cleanup job and the reuse check for no gain.
create table if not exists identity.action_tokens (
  id         uuid primary key default gen_random_uuid(),
  user_id    uuid        not null references identity.users (id) on delete cascade,
  purpose    text        not null check (purpose in ('verify_email', 'reset_password')),
  -- SHA-256 of the value, never the value. Same reasoning as refresh tokens:
  -- a dump of this table must not hand anyone a working password reset.
  token_hash text        not null,
  expires_at timestamptz not null,
  used_at    timestamptz,
  created_at timestamptz not null default now()
);

create unique index if not exists action_tokens_hash_uq
  on identity.action_tokens (token_hash);

create index if not exists action_tokens_cleanup_idx
  on identity.action_tokens (expires_at);

-- ── email verification needs somewhere to record success ─────────────────
alter table identity.users
  add column if not exists email_verified_at timestamptz;

-- ── outbox ───────────────────────────────────────────────────────────────
create table if not exists identity.outbox_events (
  id             uuid primary key default gen_random_uuid(),
  aggregate_type text        not null,
  aggregate_id   uuid        not null,
  event_type     text        not null,
  payload        jsonb       not null,
  occurred_at    timestamptz not null default now(),
  published_at   timestamptz
);

-- Partial: the relay asks "what is unsent", and that question must never
-- scan the history of everything ever published.
create index if not exists identity_outbox_unsent_idx
  on identity.outbox_events (occurred_at)
  where published_at is null;
