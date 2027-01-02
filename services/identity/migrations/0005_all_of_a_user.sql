-- Asked when an account is deleted, of everything there is. The index there was on
-- sessions has only the ones not revoked, and those that were refer to it too.
create index if not exists action_tokens_user_idx on identity.action_tokens (user_id);
create index if not exists sessions_of_user_idx on identity.sessions (user_id);
