-- One row per player, profile and snapshot day, holding only what changed since the player's previous row (see
-- history.go). A day without a row means nothing was seen in between.
CREATE TABLE IF NOT EXISTS snapshots (
	profile_id  uuid NOT NULL,
	player_uuid uuid NOT NULL,
	day         date NOT NULL,
	-- 0 normal, 1 ironman, 2 island (stranded)
	game_mode   smallint NOT NULL,
	data        bytea NOT NULL,
	PRIMARY KEY (profile_id, player_uuid, day)
);
-- Records are already compressed.
ALTER TABLE snapshots ALTER COLUMN data SET STORAGE EXTERNAL;

-- What the backend remembers between restarts: the last size it reported, and how far copying stored players got.
CREATE TABLE IF NOT EXISTS state (
	name   text PRIMARY KEY,
	at     timestamptz NOT NULL DEFAULT now(),
	detail text NOT NULL DEFAULT ''
);

-- This data can't be collected again, so an accidental DELETE or TRUNCATE is refused.
CREATE OR REPLACE FUNCTION keep_snapshots() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	RAISE EXCEPTION 'snapshots are permanent; disable the trigger keep_snapshots to remove rows on purpose';
END $$;
CREATE OR REPLACE TRIGGER keep_snapshots BEFORE DELETE OR TRUNCATE ON snapshots FOR EACH STATEMENT EXECUTE FUNCTION keep_snapshots();
