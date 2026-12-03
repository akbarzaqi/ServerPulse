# PRD: Server Management Dashboard

Nama kerja: **"ServerPulse"** (bebas diganti)

## 1. Ringkasan

Web dashboard untuk memonitor dan mengelola banyak server dari satu tempat. Server dihubungkan lewat agent ringan yang mengirim metrik ke backend. Pembeda utamanya: alert yang cerdas (anomaly detection, prediksi kapasitas, anti-noise) dan aksi operasional yang aman (allowlist, approval, audit log).

## 2. Latar Belakang & Masalah

- Admin yang punya banyak server harus SSH satu per satu untuk cek kondisi.
- Alert berbasis threshold statis sering berisik (false positive) atau telat.
- Aksi seperti restart service sering dilakukan manual tanpa jejak audit.
- Tujuan proyek: media belajar full-stack/DevOps sekaligus portofolio.

## 3. Tujuan & Non-Goals

**Tujuan**
- Monitoring real-time CPU, RAM, disk, network, uptime untuk banyak server.
- Alerting yang relevan dan tidak berisik.
- Eksekusi aksi terbatas (restart service, Docker) secara aman.
- Mudah dipasang (onboarding server < 2 menit) dan mudah didemokan.

**Non-Goals (versi awal)**
- Bukan pengganti penuh Prometheus/Zabbix.
- Tidak ada eksekusi shell bebas dari dashboard.
- Tidak ada multi-tenant/billing.
- Tidak ada mobile app native.

## 4. Target Pengguna

| Persona | Kebutuhan |
|---|---|
| **Admin** | Tambah server, atur alert, jalankan aksi, kelola user |
| **Operator** | Lihat metrik, jalankan aksi yang diizinkan |
| **Viewer** | Read-only (dashboard, grafik, log insiden) |
| **Recruiter/Reviewer** | Coba lewat demo mode tanpa setup |

## 5. Scope per Fase

**Fase 1: MVP**
- Auth (login, JWT/session)
- Add server + enrollment token
- Agent kirim metrik dasar
- Daftar server + status online/offline
- Halaman detail server dengan grafik

**Fase 2: Alerting & Insight**
- Rule alert threshold + notifikasi Telegram/email
- Alert dedup, cooldown, severity
- Anomaly detection (moving average + std dev)
- Prediksi kapasitas disk (linear regression)
- Riwayat metrik (1 jam, 24 jam, 7 hari)

**Fase 3: Aksi & Keamanan**
- Manajemen service (list, restart) dengan allowlist
- Manajemen Docker (list, start/stop, log)
- Role & permission (RBAC)
- Audit log
- Approval flow untuk aksi berisiko
- Auto-remediation dengan batas percobaan

**Fase 4: Polesan & Pembeda**
- Incident timeline
- Security posture check + skor
- Cek SSL/domain expiry
- Demo mode (data simulasi)
- Web terminal (opsional)

## 6. Functional Requirements

**Server & Agent**
- FR-1: Admin dapat membuat enrollment token sekali pakai dengan masa berlaku (misal 15 menit).
- FR-2: Agent dapat registrasi memakai token dan menerima credential permanen.
- FR-3: Agent mengirim metrik tiap 10 detik (configurable).
- FR-4: Server dianggap offline jika tidak ada heartbeat selama 30 detik.
- FR-5: Server bisa diberi tag/grup (production, staging).

**Monitoring**
- FR-6: Dashboard menampilkan ringkasan: total server, online/offline, alert aktif.
- FR-7: Grafik metrik update real-time via WebSocket.
- FR-8: Data historis bisa difilter berdasarkan rentang waktu.

**Alerting**
- FR-9: User dapat membuat rule (metrik, operator, nilai, durasi, severity).
- FR-10: Alert yang sama tidak dikirim berulang selama cooldown.
- FR-11: Alert dikelompokkan per server dan per insiden.
- FR-12: Notifikasi terkirim ke minimal satu channel (Telegram/email).
- FR-13: Sistem menandai anomali berdasarkan deviasi dari baseline.
- FR-14: Sistem menampilkan estimasi waktu disk penuh.

**Aksi**
- FR-15: Agent hanya mengeksekusi aksi dari allowlist.
- FR-16: Aksi berisiko di server berlabel production butuh approval admin lain.
- FR-17: Setiap aksi tercatat di audit log (siapa, apa, kapan, hasil).
- FR-18: Auto-restart maksimal 3 percobaan, lalu eskalasi ke notifikasi.

**User & Akses**
- FR-19: RBAC dengan role Admin, Operator, Viewer.
- FR-20: Audit log hanya bisa dibaca, tidak bisa diubah.

## 7. Non-Functional Requirements

- **Performa**: dashboard sanggup menangani 500 agent simulasi; latensi metrik ke UI < 3 detik.
- **Keamanan**: semua komunikasi TLS; secret agent di-hash di backend; agent berjalan non-root; rate limiting; validasi input.
- **Reliabilitas**: agent auto-reconnect dengan exponential backoff dan buffer metrik lokal saat putus.
- **Resource agent**: CPU < 2% dan RAM < 50 MB.
- **Retensi data**: metrik mentah 7 hari, agregat per menit 30 hari (configurable).
- **Observability**: dashboard punya endpoint health dan metrik internal.

## 8. Arsitektur (High-Level)

```
[Server + Agent] --HTTPS/WSS (outbound)--> [Backend API] --> [PostgreSQL + TimescaleDB]
                                                |
                                                +--WebSocket--> [Frontend]
                                                +--> [Alert Engine] --> [Telegram/Email]
```

**Usulan stack**: Agent di Go (`gopsutil`), backend FastAPI/NestJS, PostgreSQL + TimescaleDB, Redis (queue dan cooldown alert), frontend React/Next.js + Recharts, deploy via Docker Compose, CI/CD GitHub Actions.

## 9. Model Data (Garis Besar)

- `users` (id, email, password_hash, role)
- `servers` (id, name, hostname, ip, os, tags, status, last_seen)
- `agents` (id, server_id, secret_hash, version, enrolled_at)
- `enrollment_tokens` (token_hash, expires_at, used)
- `metrics` (time, server_id, cpu, ram, disk, net_in, net_out, load)
- `alert_rules` (id, metric, operator, threshold, duration, severity, channel)
- `alerts` (id, rule_id, server_id, status, started_at, resolved_at)
- `tasks` (id, server_id, action, params, status, requested_by, approved_by, result)
- `audit_logs` (id, user_id, action, target, timestamp, detail)

## 10. Endpoint API Utama

| Area | Endpoint |
|---|---|
| Auth | `POST /auth/login`, `POST /auth/logout` |
| Server | `GET/POST /servers`, `GET /servers/:id`, `DELETE /servers/:id` |
| Enrollment | `POST /enroll/token`, `POST /agent/register` |
| Metrik | `POST /agent/metrics`, `GET /servers/:id/metrics?range=` |
| Alert | `GET/POST /alert-rules`, `GET /alerts` |
| Aksi | `POST /servers/:id/actions`, `POST /tasks/:id/approve` |
| Audit | `GET /audit-logs` |
| Realtime | `WS /ws` (frontend), `WS /agent/ws` (agent) |

## 11. Metrik Keberhasilan

- Onboarding server baru < 2 menit
- Dashboard stabil dengan 500 agent simulasi
- Alert false positive turun dibanding threshold statis (diuji di data simulasi)
- Test coverage backend ≥ 70%
- Demo online bisa diakses tanpa setup, README dengan diagram arsitektur dan GIF demo

## 12. Risiko & Mitigasi

| Risiko | Mitigasi |
|---|---|
| Scope terlalu besar | Kerjakan per fase, Fase 1 harus selesai dulu |
| Celah keamanan di eksekusi perintah | Allowlist ketat, non-root, audit log |
| Data metrik membengkak | Retensi + downsampling |
| Alert noise | Dedup, cooldown, severity |
| Susah didemokan | Demo mode dengan data simulasi |

## 13. Milestone (Estimasi, Bisa Disesuaikan)

| Minggu | Target |
|---|---|
| 1-2 | Setup proyek, auth, agent kirim metrik, daftar server |
| 3-4 | Grafik real-time, historis, heartbeat |
| 5-6 | Alert engine + notifikasi, anti-noise |
| 7-8 | Anomaly detection + prediksi disk |
| 9-10 | Aksi, RBAC, audit log, approval |
| 11-12 | Demo mode, dokumentasi, load test, deploy |

## 14. Pertanyaan Terbuka

1. Backend pakai bahasa/framework apa?
2. Notifikasi utama: Telegram atau email dulu?
3. Mau di-host di mana untuk demo (VPS, Railway, dll)?
4. Web terminal masuk scope atau jadi bonus?
5. OS target agent: Linux saja, atau Windows juga?
