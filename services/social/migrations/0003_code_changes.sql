-- Who was inside when the owner last changed the invite code.
--
-- Everybody comes back into a room by the code they first used, after a
-- reload or a dropped connection. Without this, changing the code would put
-- out everybody it was meant not to disturb, one blink at a time.
--
-- Still no membership table: a room whose code never changed has no rows.
create table if not exists social.room_admissions (
  room_id uuid not null references social.rooms (id) on delete cascade,
  user_id uuid not null,
  primary key (room_id, user_id)
);
