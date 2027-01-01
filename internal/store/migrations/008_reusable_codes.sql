-- 何度でも使える登録コード（App Store の審査用。MYVOIP_REUSABLE_ENROLLMENT_CODES=true の環境だけで使える）
ALTER TABLE enrollment_codes ADD COLUMN IF NOT EXISTS reusable BOOLEAN NOT NULL DEFAULT FALSE;
