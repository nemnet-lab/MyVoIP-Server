-- 電話に出られないときの案内音声・転送と、応答不可時間。

-- 利用者が登録した案内音声（8kHz・モノラル・16bit の WAV）。登録しなければ既定の案内音声を使う
CREATE TABLE IF NOT EXISTS announcement_files (
    id            TEXT PRIMARY KEY,
    owner_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name          TEXT NOT NULL,
    duration_ms   INTEGER NOT NULL,
    size_bytes    INTEGER NOT NULL,
    data          BYTEA NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS announcement_files_owner ON announcement_files(owner_user_id);

-- 内線ごと（extension）か、利用者の一括設定（user_id）のどちらか一方の設定。
-- action は ''（何もしない）・'announce'（案内音声）・'forward'（転送）。announcement_id が NULL なら既定の案内音声
CREATE TABLE IF NOT EXISTS answer_settings (
    extension                 TEXT UNIQUE REFERENCES extensions(number) ON DELETE CASCADE,
    user_id                   TEXT UNIQUE REFERENCES users(id) ON DELETE CASCADE,
    ring_seconds              INTEGER NOT NULL DEFAULT 0,
    noanswer_action           TEXT NOT NULL DEFAULT '',
    noanswer_number           TEXT NOT NULL DEFAULT '',
    noanswer_announcement_id  TEXT REFERENCES announcement_files(id) ON DELETE SET NULL,
    away_action               TEXT NOT NULL DEFAULT '',
    away_number               TEXT NOT NULL DEFAULT '',
    away_announcement_id      TEXT REFERENCES announcement_files(id) ON DELETE SET NULL,
    away_windows              JSONB NOT NULL DEFAULT '[]',
    updated_at                TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((extension IS NULL) <> (user_id IS NULL))
);

-- 一括設定を使うか（TRUE のあいだ、内線ごとの設定は残したまま使わない）
ALTER TABLE users ADD COLUMN IF NOT EXISTS answer_bulk BOOLEAN NOT NULL DEFAULT FALSE;
