-- Indeks untuk job pembersihan data kedaluwarsa (MaintenanceRepository.PurgeExpired).
CREATE INDEX IF NOT EXISTS idempotency_records_retention ON idempotency_records(retention_until);
CREATE INDEX IF NOT EXISTS refresh_tokens_expires ON refresh_tokens(expires_at);
CREATE INDEX IF NOT EXISTS identity_action_tokens_expires ON identity_action_tokens(expires_at);
