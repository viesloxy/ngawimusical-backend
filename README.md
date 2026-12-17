# NgawiMusical Backend

![Go](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white)
![Fiber](https://img.shields.io/badge/Fiber-v2-00ACD7)
![PostgreSQL](https://img.shields.io/badge/PostgreSQL-16-4169E1?logo=postgresql&logoColor=white)
![Redis](https://img.shields.io/badge/Redis-7-DC382D?logo=redis&logoColor=white)
![Docker Compose](https://img.shields.io/badge/Docker-Compose-2496ED?logo=docker&logoColor=white)

REST API penjualan tiket konser. Masalah utama yang diselesaikan: banyak orang berebut stok yang sedikit pada saat bersamaan, tanpa ada tiket yang terjual melebihi kuota.

Yang dijamin sistem:

- **Stok tidak pernah negatif**, termasuk saat banyak request masuk bersamaan.
- **Tiket dibatasi per akun**, dan satu akun hanya boleh punya satu hold aktif per konser.
- **Request aman diulang.** Klik ganda atau koneksi putus tidak menghasilkan dua booking.
- **Stok kembali sendiri** bila pembeli tidak melanjutkan sampai batas waktu.

Proyek ini adalah tugas kelompok mata kuliah Pemrograman Backend Lanjut. Pembayaran dan e-ticket belum dibuat, lihat [Status fitur](#status-fitur).

## Daftar isi

- [Status fitur](#status-fitur)
- [Mulai cepat](#mulai-cepat)
- [Arsitektur](#arsitektur)
- [Model data](#model-data)
- [API](#api)
- [Konfigurasi](#konfigurasi)
- [Pengembangan](#pengembangan)
- [Pemecahan masalah](#pemecahan-masalah)
- [Tim](#tim)

## Status fitur

| Fitur | Status |
| --- | --- |
| Register, login, refresh token, logout | Tersedia |
| Verifikasi email dan reset password lewat email | Tersedia |
| Katalog event publik | Tersedia |
| Kelola event dan tier: draft, publish, jeda, tutup, batal, selesai, arsip | Tersedia |
| Hold tiket dan pembatalan hold, dengan idempotency | Tersedia |
| Pelepasan otomatis hold yang kedaluwarsa atau milik event yang dibatalkan | Tersedia |
| Pembayaran, webhook, dan refund | Belum, tabel sudah disiapkan |
| E-ticket dan check-in | Belum, tabel sudah disiapkan |
| Ulasan (MongoDB) | Belum, koneksi dan index sudah disiapkan |
| Waiting room dan admission pass | Belum |
| Load test dan CI | Belum |

Karena pembayaran belum ada, alur pembelian saat ini berhenti di hold. Verifikasi email juga belum menjadi syarat untuk membuat hold.

## Mulai cepat

Anda hanya membutuhkan Git dan Docker dengan Docker Compose. Semua perintah di dokumen ini memakai bash. Di Windows, jalankan lewat Git Bash.

```bash
git clone https://github.com/viesloxy/ngawimusical-backend.git
cd ngawimusical-backend
docker compose up -d --build
```

Cara ini tidak memerlukan file `.env`, karena nilai untuk pengembangan sudah ada di `docker-compose.yml`. Migrasi database berjalan otomatis saat aplikasi menyala.

Pastikan semua dependency siap:

```bash
curl http://localhost:8080/health/ready
```

| Layanan | Alamat |
| --- | --- |
| API | `http://localhost:8080/api/v1` |
| Kotak masuk email uji (Mailpit) | `http://localhost:8025` |
| Swagger UI, mati secara bawaan | `http://localhost:8080/swagger/index.html` |

Untuk menyalakan Swagger UI:

```bash
SWAGGER_ENABLED=true docker compose up -d api
```

### Coba alur utama

Langkah yang sama juga bisa dijalankan dari Swagger UI, kecuali perubahan peran pada langkah 1.

**1. Daftar dan jadikan akun itu organizer.** Akun baru selalu berperan attendee. Belum ada endpoint untuk mengubah peran, jadi ubah lewat database.

```bash
API=http://localhost:8080/api/v1
JSON='Content-Type: application/json'

curl -X POST $API/auth/register -H "$JSON" \
  -d '{"username":"sugeng","email":"sugeng@example.com","password":"rahasia123"}'

docker compose exec postgres psql -U ngawimusical -d ngawimusical -c \
  "UPDATE users SET role_id = (SELECT id FROM roles WHERE name = 'organizer') WHERE email = 'sugeng@example.com';"
```

**2. Login**, lalu salin `access_token` dari respons.

```bash
curl -X POST $API/auth/login -H "$JSON" \
  -d '{"email":"sugeng@example.com","password":"rahasia123"}'

AUTH='Authorization: Bearer <access_token>'
```

**3. Buat event, tambah tier, lalu publish.** Sesuaikan `EVENT` dan `TIER` dengan `id` pada respons.

```bash
curl -X POST $API/events -H "$AUTH" -H "$JSON" -d '{
  "title": "Konser Alun-Alun", "venue": "Alun-Alun Ngawi",
  "venue_capacity": 100, "max_tickets_per_user": 4,
  "sale_open_at": "2026-01-01T00:00:00Z", "sale_close_at": "2030-12-31T00:00:00Z",
  "starts_at": "2031-01-10T12:00:00Z", "ends_at": "2031-01-10T15:00:00Z"}'
EVENT=1

curl -X POST $API/events/$EVENT/tiers -H "$AUTH" -H "$JSON" \
  -d '{"code":"VIP","name":"VIP","price_amount":500000,"fee_amount":5000,"quota":10}'
TIER=1

curl -X POST $API/events/$EVENT/publish -H "$AUTH"
```

**4. Buat hold.** Jalankan dua kali: respons kedua berisi booking yang sama, bukan booking baru.

```bash
curl -X POST $API/bookings -H "$AUTH" -H "$JSON" \
  -H 'Idempotency-Key: contoh-hold-0000001' \
  -d "{\"event_id\":$EVENT,\"tier_id\":$TIER,\"quantity\":2}"
```

## Arsitektur

### Gambaran sistem

Seluruh aplikasi adalah satu binary Go. Flag `-role` menentukan proses yang dijalankan: `api`, `worker`, `scheduler`, atau `all`.

```mermaid
flowchart LR
    Client([Client]) -->|HTTP| API

    subgraph App [Satu binary Go]
        API[API<br/>Fiber]
        Worker[Worker<br/>relay outbox dan kirim email]
        Scheduler[Scheduler<br/>lepas hold dan bersihkan data]
    end

    API -->|transaksi| PG[(PostgreSQL<br/>sumber kebenaran)]
    API -->|rate limit| RA[(Redis<br/>admission)]
    Worker -->|baca outbox| PG
    Worker <-->|antrean Asynq| RQ[(Redis<br/>queue)]
    Worker -->|SMTP| Mail[Server email<br/>Mailpit saat pengembangan]
    Scheduler -->|tiap 5 detik| PG
```

| Proses | Tugas |
| --- | --- |
| API | Melayani HTTP. Semua perubahan data selesai dalam transaksi PostgreSQL sebelum respons dikirim. |
| Worker | Memindahkan event dari tabel `outbox` ke antrean Asynq, lalu mengirim email verifikasi dan reset password. |
| Scheduler | Melepas hold yang lewat batas waktu setiap 5 detik, dan menghapus data kedaluwarsa setiap jam. |

MongoDB ikut dijalankan dan diperiksa oleh `/health/ready`, tetapi belum dipakai fitur apa pun.

### Lapisan kode

Kode mengikuti Clean Architecture. Panggilan hanya berjalan satu arah, dari HTTP ke database.

```mermaid
flowchart LR
    R[route dan middleware] --> S[app/service<br/>HTTP]
    S --> U[app/usecase<br/>aturan bisnis dan transaksi]
    U --> P[app/repository<br/>SQL]
    P --> D[(PostgreSQL)]
    S -.-> M[app/model<br/>entity, DTO, aturan status]
    U -.-> M
    P -.-> M
```

| Lapisan | Boleh | Tidak boleh |
| --- | --- | --- |
| `app/service` | Membaca request, memanggil usecase, menyusun respons | Menulis SQL, memegang repository |
| `app/usecase` | Menentukan aturan bisnis, hak akses, dan batas transaksi | Menerima `*fiber.Ctx`, menulis SQL |
| `app/repository` | Menjalankan SQL | Memanggil usecase, mengimpor Fiber |
| `app/model` | Menyimpan entity, DTO, dan aturan perpindahan status | Mengimpor package lain di proyek ini |

Fungsi HTTP berada di `app/service`. Proyek ini tidak memakai folder `controller/` atau `handler/`.

```text
.
├── main.go          merakit dependency dan memilih proses lewat -role
├── app/
│   ├── model/       entity, DTO, aturan perpindahan status
│   ├── repository/  query PostgreSQL
│   ├── usecase/     aturan bisnis dan transaksi
│   └── service/     endpoint HTTP
├── config/          pembacaan dan validasi environment
├── database/        koneksi, transaction manager, dan migrations/
├── helper/          error, respons, validasi, cursor, kriptografi
├── middleware/      request id, autentikasi, rate limit
├── route/           pendaftaran endpoint
├── worker/          relay outbox, consumer, scheduler, SMTP
└── docs/            dokumen OpenAPI hasil generate
```

### Alur hold tiket

Hold adalah bagian terpenting sistem. Semua langkah di bawah berada dalam satu transaksi, jadi hasilnya tersimpan semua atau tidak sama sekali.

```mermaid
sequenceDiagram
    actor C as Client
    participant A as API
    participant P as PostgreSQL

    C->>A: POST /bookings dengan Idempotency-Key
    A->>P: BEGIN
    A->>P: Kunci event (FOR SHARE)
    A->>P: Simpan atau baca Idempotency-Key
    alt Key sudah selesai dipakai
        A-->>C: 201, booking yang sama
    else Key baru
        A->>P: Kunci batas tiket milik akun (FOR UPDATE)
        A->>P: UPDATE tier, hanya bila sisa stok cukup
        alt Stok tidak cukup
            A->>P: ROLLBACK
            A-->>C: 409 SOLD_OUT
        else Stok cukup
            A->>P: Simpan booking, ledger, outbox, dan audit
            A->>P: COMMIT
            A-->>C: 201, status HELD
        end
    end
```

Hold berlaku 10 menit (`expires_at`). Stok baru dilepas 2 menit kemudian (`release_at`), sebagai jeda untuk pembayaran yang terlambat masuk.

### Siklus status

Event:

```mermaid
stateDiagram-v2
    [*] --> DRAFT
    DRAFT --> PUBLISHED: publish
    DRAFT --> ARCHIVED: archive
    PUBLISHED --> CANCELLED: cancel
    PUBLISHED --> COMPLETED: complete, setelah ends_at
```

Selama `PUBLISHED`, penjualan diatur terpisah oleh `sale_control`: `ENABLED` dan `PAUSED` bisa bolak-balik, sedangkan `CLOSED` permanen. Data event dan tier hanya bisa diubah selama `DRAFT`.

Booking:

```mermaid
stateDiagram-v2
    [*] --> HELD: buat hold
    HELD --> CANCELLED: dibatalkan pemilik atau event dibatalkan
    HELD --> EXPIRED: lewat release_at
```

Status `PAYMENT_PENDING`, `CONFIRMED`, `REFUND_PENDING`, dan `REFUNDED` sudah didefinisikan untuk pembayaran, tetapi belum dipakai.

### Keputusan desain

| Keputusan | Alasan |
| --- | --- |
| Stok dijaga PostgreSQL, bukan Redis | Stok, booking, dan ledger harus berubah bersama. Constraint `CHECK` di database menjadi pengaman terakhir. |
| Urutan penguncian baris selalu sama | Semua operasi mengunci event, idempotency, batas akun, booking, lalu tier, sehingga risiko deadlock kecil. |
| Event asinkron lewat tabel `outbox` | Event tersimpan bersama datanya, jadi tidak hilang saat Redis mati. Pengiriman gagal dicoba lagi dengan jeda 1 detik sampai 5 menit. |
| Redis dipisah dua | Lonjakan antrean tidak mengganggu rate limit, dan sebaliknya. |
| Data milik orang lain dijawab `404`, bukan `403` | Keberadaan data tidak bocor. |
| Register tidak memberi token | Pendaftaran dan sesi dipisah, jadi pengguna harus login. |

### Keamanan

- Password disimpan dengan bcrypt. Refresh token dan token email disimpan sebagai hash SHA-256.
- Access token berlaku 15 menit. Refresh token berlaku 7 hari dan hanya bisa dipakai sekali. Bila token lama dipakai lagi, seluruh sesi dari login itu dicabut.
- Status akun dan peran diperiksa ke database pada setiap request yang memerlukan login.
- Token email dienkripsi dengan AES-256-GCM selama berada di outbox.
- Endpoint login, register, dan token email dibatasi 5 percobaan per menit.
- Dengan `APP_ENV=production`, aplikasi menolak menyala bila masih memakai secret bawaan atau koneksi database tanpa TLS.

## Model data

Relasi tabel inti:

```mermaid
erDiagram
    users ||--o{ events : mengelola
    users ||--o{ bookings : membuat
    users ||--o{ refresh_tokens : memiliki
    events ||--|{ ticket_tiers : memiliki
    events ||--o{ bookings : menerima
    events ||--o{ user_event_limits : membatasi
    users ||--o{ user_event_limits : dibatasi
    ticket_tiers ||--o{ bookings : dipesan
    bookings ||--o{ inventory_movements : dicatat
```

| Kelompok | Tabel | Dipakai |
| --- | --- | --- |
| Akun | `users`, `roles`, `refresh_tokens`, `identity_action_tokens` | Ya |
| Event | `events`, `ticket_tiers`, `user_event_limits` | Ya |
| Booking | `bookings`, `idempotency_records`, `inventory_movements` | Ya |
| Operasional | `outbox`, `consumer_receipts`, `notification_deliveries`, `audit_logs` | Ya |
| Disiapkan | `role_permissions`, `event_staff`, `booking_changes`, `admission_redemptions`, `payment_attempts`, `payment_inbox`, `refunds`, `tickets`, `check_ins`, `operational_exceptions` | Belum |

Aturan yang dijaga langsung oleh database:

- `held_count + sold_count + retired_count <= quota` pada setiap tier.
- `held + purchased_total <= frozen_max` untuk setiap akun pada setiap event.
- Satu akun hanya punya satu booking aktif per event.

Nominal uang disimpan sebagai bilangan bulat rupiah, dan waktu disimpan dalam UTC. File migrasi ada di [`database/migrations`](database/migrations).

## API

Semua path di bawah diawali `/api/v1`. Endpoint yang memerlukan login memakai header `Authorization: Bearer <access_token>`. Detail request dan respons tersedia di Swagger UI.

### Peran

| Peran | Hak akses |
| --- | --- |
| Pengunjung | Melihat event yang sudah dipublikasikan beserta tiernya |
| Attendee | Semua hak pengunjung, ditambah membuat dan membatalkan hold miliknya |
| Organizer | Semua hak attendee, ditambah mengelola event miliknya |
| Admin | Mengelola semua event dan melihat booking siapa pun |
| Gate staff | Belum punya fitur khusus, disiapkan untuk check-in |

### Autentikasi

| Method | Path | Akses | Keterangan |
| --- | --- | --- | --- |
| POST | `/auth/register` | Publik | Membuat akun attendee, tanpa token |
| GET | `/auth/register/created` | Publik | Halaman status setelah pendaftaran |
| POST | `/auth/login` | Publik | Memberi access token dan refresh token |
| POST | `/auth/refresh` | Refresh token | Menukar refresh token dengan pasangan baru |
| POST | `/auth/logout` | Refresh token | Mencabut sesi |
| GET | `/auth/me` | Login | Profil pengguna |
| POST | `/auth/verify-email/request` | Login | Mengirim token verifikasi, berlaku 24 jam |
| POST | `/auth/verify-email` | Token email | Mengonfirmasi email |
| POST | `/auth/password/forgot` | Publik | Mengirim token reset, berlaku 30 menit. Selalu `204` |
| POST | `/auth/password/reset` | Token email | Mengganti password dan mencabut semua sesi |

### Event dan tier

Akses "Pengelola" berarti organizer pemilik event atau admin.

| Method | Path | Akses | Keterangan |
| --- | --- | --- | --- |
| GET | `/events` | Publik | Daftar event yang sudah dipublikasikan |
| GET | `/events/:id` | Publik | Selain `PUBLISHED`, hanya terlihat oleh pengelola |
| GET | `/events/:id/tiers` | Publik | Tier dan sisa stok |
| POST | `/events` | Organizer, admin | Membuat event `DRAFT` |
| PATCH | `/events/:id` | Pengelola | Hanya saat `DRAFT`, wajib mengirim `version` |
| POST | `/events/:id/tiers` | Pengelola | Hanya saat `DRAFT` |
| PATCH | `/tiers/:id` | Pengelola | Hanya saat `DRAFT`, wajib mengirim `version` |
| DELETE | `/tiers/:id` | Pengelola | Hanya saat `DRAFT` |
| POST | `/events/:id/publish` | Pengelola | Membuka event untuk publik |
| POST | `/events/:id/pause` | Pengelola | Menjeda penjualan |
| POST | `/events/:id/resume` | Pengelola | Melanjutkan penjualan |
| POST | `/events/:id/close` | Pengelola | Menutup penjualan secara permanen |
| POST | `/events/:id/cancel` | Pengelola | Membatalkan event, wajib mengirim `reason` |
| POST | `/events/:id/complete` | Pengelola | Menandai selesai, setelah `ends_at` |
| POST | `/events/:id/archive` | Pengelola | Mengarsipkan event `DRAFT` |

Event bisa dipublikasikan bila punya tier dengan kuota, dan penjualannya tutup minimal 12 menit sebelum konser dimulai.

### Booking

| Method | Path | Akses | Keterangan |
| --- | --- | --- | --- |
| POST | `/bookings` | Login | Membuat hold 1 sampai 4 tiket, wajib `Idempotency-Key` |
| GET | `/bookings` | Login | Daftar booking milik sendiri |
| GET | `/bookings/:id` | Pemilik, admin | Detail booking |
| POST | `/bookings/:id/cancel` | Pemilik | Membatalkan hold, wajib `Idempotency-Key` |

`Idempotency-Key` adalah teks unik 16 sampai 128 karakter yang dibuat client untuk setiap operasi. Pakai key yang sama saat mengulang request, dan key baru untuk operasi baru.

### Health check

`GET /health/live` memeriksa apakah proses hidup. `GET /health/ready` memeriksa PostgreSQL, kedua Redis, dan MongoDB. Keduanya juga tersedia di bawah `/api/v1`.

### Format respons

Respons sukses:

```json
{
  "status": "success",
  "msg": "Berhasil.",
  "data": {},
  "request_id": "req_..."
}
```

Respons error:

```json
{
  "status": "error",
  "msg": "Nilai field tidak valid.",
  "error": {
    "code": "VALIDATION_FAILED",
    "message": "Nilai field tidak valid.",
    "fields": { "quantity": "..." },
    "retryable": false
  },
  "request_id": "req_..."
}
```

Respons `204` tidak punya body. Daftar memakai cursor: kirim `limit` (1 sampai 100, bawaan 20), lalu kirim `next_cursor` dari respons sebagai `cursor` untuk halaman berikutnya.

<details>
<summary>Daftar kode error</summary>

| HTTP | Kode | Arti |
| --- | --- | --- |
| 400 | `MALFORMED_JSON` | Body bukan JSON yang valid |
| 400 | `TOKEN_INVALID` | Token email salah, kedaluwarsa, atau sudah dipakai |
| 401 | `UNAUTHENTICATED` | Belum login, token tidak sah, atau kredensial salah |
| 403 | `FORBIDDEN` | Peran tidak punya hak |
| 404 | `RESOURCE_NOT_FOUND` | Data tidak ada atau bukan milik Anda |
| 409 | `EMAIL_ALREADY_REGISTERED`, `USERNAME_TAKEN` | Akun sudah ada |
| 409 | `SOLD_OUT` | Stok tier tidak cukup |
| 409 | `USER_LIMIT_EXCEEDED` | Melebihi batas tiket per akun |
| 409 | `ACTIVE_HOLD_EXISTS` | Masih punya hold aktif di event ini |
| 409 | `SALE_NOT_ACTIVE` | Penjualan belum buka, dijeda, atau sudah tutup |
| 409 | `BOOKING_NOT_CANCELLABLE` | Status booking tidak bisa dibatalkan |
| 409 | `IDEMPOTENCY_KEY_REUSED` | Key sudah dipakai untuk isi request yang berbeda |
| 409 | `OPERATION_IN_PROGRESS` | Request dengan key yang sama masih diproses |
| 409 | `EVENT_CONFIGURATION_FROZEN` | Event atau tier sudah tidak bisa diubah |
| 409 | `INVALID_STATE_TRANSITION` | Perpindahan status tidak diizinkan |
| 409 | `VERSION_CONFLICT` | Data sudah diubah pihak lain, muat ulang |
| 409 | `TIER_CODE_TAKEN` | Kode tier sudah dipakai di event ini |
| 422 | `VALIDATION_FAILED` | Nilai field tidak valid, lihat `error.fields` bila ada |
| 429 | `RATE_LIMITED` | Terlalu banyak percobaan, lihat header `Retry-After` |
| 503 | `SYSTEM_BUSY`, `DEPENDENCY_UNAVAILABLE` | Sistem sibuk atau dependency mati, boleh diulang |

</details>

## Konfigurasi

Aplikasi membaca environment variable, atau file `.env` di folder proyek. Semua variabel ada di [`.env.example`](.env.example). Yang paling sering diubah:

| Variabel | Bawaan | Kegunaan |
| --- | --- | --- |
| `APP_ENV` | `development` | `production` mengaktifkan pemeriksaan keamanan saat aplikasi menyala |
| `APP_PORT` | `8080` | Port API |
| `API_PORT` | `8080` | Port API di komputer Anda, khusus Docker Compose |
| `SWAGGER_ENABLED` | `false` | Menyalakan Swagger UI |
| `LOG_LEVEL` | `debug` | `debug`, `info`, `warn`, atau `error` |
| `DB_HOST`, `DB_PORT`, `DB_USER`, `DB_PASSWORD`, `DB_NAME` | `127.0.0.1`, `5432`, `ngawimusical` | Koneksi PostgreSQL |
| `REDIS_ADMISSION_ADDR` | `127.0.0.1:6379` | Redis untuk rate limit |
| `REDIS_QUEUE_ADDR` | `127.0.0.1:6380` | Redis untuk antrean |
| `HOLD_TTL` | `10m` | Lama hold berlaku |
| `RELEASE_GRACE` | `120s` | Jeda sebelum stok dilepas |
| `LOGIN_RATE_LIMIT_PER_MINUTE` | `5` | Batas login dan token email |
| `REGISTER_RATE_LIMIT_PER_MINUTE` | `5` | Batas register |
| `SMTP_ADDR`, `SMTP_FROM` | `127.0.0.1:1025`, `no-reply@ngawimusical.local` | Server dan alamat pengirim email |

Untuk production, isi juga secret berikut dengan nilai acak yang berbeda-beda:

| Variabel | Syarat |
| --- | --- |
| `JWT_ACCESS_SECRET`, `ADMISSION_PASS_SECRET`, `CURSOR_SECRET` | Minimal 32 karakter |
| `TICKET_TOKEN_ENC_KEY` | Base64 dari 32 byte, misalnya hasil `openssl rand -base64 32` |
| `DB_PASSWORD` | Bukan nilai bawaan, dengan `DB_SSLMODE` selain `disable` |

Dua hal yang perlu diketahui:

- `docker-compose.yml` hanya untuk pengembangan dan hanya meneruskan sebagian variabel. Misalnya, `HOLD_TTL` di `.env` tidak berpengaruh pada container kecuali Anda menambahkannya ke `docker-compose.yml`. Alamat SMTP di dalam container juga selalu menunjuk ke Mailpit.
- Variabel `PAYMENT_*`, `NOTIFICATION_*`, `QUEUE_*`, `RESERVE_*`, `METRICS_*`, dan `OTEL_*` di `.env.example` disiapkan untuk fitur mendatang dan belum berpengaruh.

## Pengembangan

### Menjalankan tanpa container aplikasi

Cara ini memerlukan Go 1.26 atau lebih baru. Docker hanya dipakai untuk dependency.

```bash
cp .env.example .env
docker compose up -d postgres redis-admission redis-queue mongo mailpit
go run . -role=all
```

### Pengujian

Jalankan sebelum membuka pull request:

```bash
gofmt -l .        # tidak boleh ada output
go vet ./...
go build ./...
go test ./... -count=1 -shuffle=on
```

Integration test memakai PostgreSQL dan Redis sungguhan, dan **dilewati otomatis** bila keduanya tidak tersedia. Agar ikut berjalan, siapkan database khusus supaya data pengembangan tidak tersentuh:

```bash
docker compose up -d --wait postgres redis-queue
docker compose exec postgres createdb -U ngawimusical ngawimusical_test
DB_NAME=ngawimusical_test go test ./... -count=1 -shuffle=on
```

### Dokumentasi OpenAPI

Isi Swagger UI dibuat dari komentar di `app/service`. Setelah mengubahnya, buat ulang dan commit hasilnya:

```bash
go tool swag init -g main.go -o docs
```

### Migrasi database

Tambahkan file bernomor urut di `database/migrations`, misalnya `005_nama_perubahan.sql`. Jangan mengubah file yang sudah pernah dijalankan. Migrasi aman walaupun API, worker, dan scheduler menyala bersamaan.

### Alur kontribusi

1. Buat branch dari `main`, misalnya `feat/nama-fitur`.
2. Buat commit kecil berbahasa Indonesia dengan format `tipe(cakupan): isi`, contohnya `fix(booking): lepas stok saat hold dibatalkan`.
3. Buka pull request. Review dari code owner wajib sebelum merge.
4. Gabungkan dengan merge commit, bukan squash, agar riwayat kontribusi tetap terlihat.

Jangan commit file `.env` atau kredensial.

## Pemecahan masalah

| Gejala | Penyebab dan solusi |
| --- | --- |
| Port 8080 sudah dipakai | Jalankan `API_PORT=18080 docker compose up -d`, lalu buka port 18080. |
| Email tidak terkirim saat memakai `go run . -role=api` | Email dikirim oleh worker. Pakai `-role=all`, atau jalankan `-role=worker` di terminal lain. |
| `403 FORBIDDEN` saat membuat event | Akun masih attendee. Ubah perannya seperti pada [Coba alur utama](#coba-alur-utama). |
| `TICKET_TOKEN_ENC_KEY harus base64 dari 32 byte` | Isi dengan hasil `openssl rand -base64 32`. |
| Login terus menjawab `429` | Batasnya 5 percobaan per menit. Tunggu sesuai header `Retry-After`. |

## Tim

| Anggota | NIM | GitHub | Tanggung jawab |
| --- | --- | --- | --- |
| Muhammad Ikhsanudin Arsalan | 434241083 | [@ZaganJade](https://github.com/ZaganJade) | Autentikasi, otorisasi, keamanan API |
| Vito Aditya | 434241084 | [@viesloxy](https://github.com/viesloxy) | Git Master, infrastruktur, integrasi |
| Muhammad Rizki Ibrahim | 434241085 | [@rzkibrahim](https://github.com/rzkibrahim) | Event, booking, konkurensi, worker |

Riwayat pekerjaan tiap anggota ada di [daftar pull request](https://github.com/viesloxy/ngawimusical-backend/pulls?q=is%3Apr+is%3Amerged). Laporkan masalah lewat [Issues](https://github.com/viesloxy/ngawimusical-backend/issues).
