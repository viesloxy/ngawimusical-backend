-- Relay outbox: hitung percobaan dan simpan alasan gagal agar event beracun terlihat dan di-backoff.
ALTER TABLE outbox ADD COLUMN IF NOT EXISTS attempts INT NOT NULL DEFAULT 0;
ALTER TABLE outbox ADD COLUMN IF NOT EXISTS last_error TEXT NULL;
