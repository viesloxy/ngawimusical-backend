-- Indeks untuk query yang sudah ada di repository. Postgres tidak membuat indeks otomatis pada kolom FK.

-- RevokeRefreshFamily dan revokeAllRefreshTokens (logout, reuse token, ganti password)
CREATE INDEX IF NOT EXISTS refresh_tokens_user_active ON refresh_tokens(user_id) WHERE revoked_at IS NULL;
CREATE INDEX IF NOT EXISTS refresh_tokens_family_active ON refresh_tokens(family_id) WHERE revoked_at IS NULL;

-- credentialChanged membatalkan token aksi yang masih terbuka milik user
CREATE INDEX IF NOT EXISTS identity_action_tokens_user_open ON identity_action_tokens(user_id) WHERE consumed_at IS NULL;

-- ListActiveEventStaff mencari berdasarkan user (PK event_staff diawali event_id)
CREATE INDEX IF NOT EXISTS event_staff_user ON event_staff(user_id, status);

-- ListByEventID (paginasi cursor), ListActiveByEventID, ListConfirmedByEventID
CREATE INDEX IF NOT EXISTS bookings_event_cursor ON bookings(event_id, created_at DESC, id DESC);

-- Pemeriksaan FK dan pencarian riwayat per booking
CREATE INDEX IF NOT EXISTS inventory_movements_booking ON inventory_movements(booking_id);
CREATE INDEX IF NOT EXISTS booking_changes_booking ON booking_changes(booking_id);
