-- Web 管理画面：操作のたびに Discord でログインの条件（ギルドのメンバー・ロール）を確かめるため、
-- セッションに Discord のアクセストークンを暗号化して持たせる（DISCORD_BOT_TOKEN を使う構成では NULL）。
-- この列のない古いセッションは、次の操作でログインし直しになる
ALTER TABLE web_sessions ADD COLUMN IF NOT EXISTS discord_token_enc BYTEA;
