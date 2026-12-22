# Walkie

Walkie-talkie lewat browser untuk SMKS Islam Bustanul Ulum Pakusari. Server ditulis dengan Go (hanya pustaka standar),
HP cukup membuka halamannya di Chrome.

- **Umum**: ruang bersama untuk kenalan (chat + suara).
- **Frekuensi**: ruang dengan kode (misal `145.250`). Siapa pun bisa membuat dan membagikan kodenya; hanya yang tahu kode yang bisa masuk. Frekuensi kosong terhapus sendiri setelah 30 menit.
- Bicara dengan menahan tombol, dan beberapa orang boleh bicara bersamaan seperti Discord. Suara orang tertentu bisa dibisukan dengan mengetuk fotonya.
- **Teman**: ketuk foto seseorang lalu Tambah teman. Tab Teman menampilkan permintaan masuk, status online teman (di Umum / di frekuensi, kode tidak dibocorkan), dan tombol Ngobrol yang membuat frekuensi pribadi lalu mengirim ajakan ke teman. Disimpan di `data/friends.json`.
- **Keamanan**:
  - Blokir orang lain (dua arah: chat, suara, pertemanan, ajakan). Daftar blokir di menu Akun.
  - Laporkan ke admin dengan alasan; laporan menyertakan pesan chat terakhir orang itu sebagai bukti. Admin memproses di menu Kelola: Blokir akun (langsung terputus, tidak bisa masuk) atau Abaikan. Data di `data/blocks.json` dan `data/reports.json`.
  - Pembuat frekuensi menjadi pemilik (👑): bisa mengunci frekuensi (hanya teman yang diajak bisa masuk), memberi sandi, dan mengeluarkan orang (tidak bisa masuk lagi selama frekuensi masih ada). Admin bisa mengatur semua frekuensi.
- **Profil**: warna dan emoji avatar, bio singkat, dan sampai 5 minat. Di setiap ruang, orang dengan minat sama tampil paling depan dengan tanda ✨.
- **Pasang ke layar utama (PWA)** dan **notifikasi** (Web Push) untuk permintaan pertemanan, teman baru, dan ajakan ngobrol saat Walkie tidak dibuka. Teman yang offline tetap bisa diajak bila notifikasinya menyala. Kunci VAPID dibuat otomatis di `data/vapid.json` (jangan dihapus, nanti semua langganan notifikasi harus dibuat ulang); langganan di `data/push.json`. Butuh HTTPS. Isi `-kontak` dengan email admin, misal `-kontak mailto:admin@rzk.biz.id`.
- **Pesan pribadi** antar teman: tersimpan di server (`data/dm/`, 200 pesan terakhir per pasangan, tidak terenkripsi di disk), penanda belum dibaca, dan notifikasi saat Walkie tidak dibuka. Percakapan dihapus bila salah satu memblokir.
- **Obrolan lengkap** (chat ruang dan pesan pribadi):
  - Edit dan hapus pesan sendiri (⋮ atau tekan lama). Pemilik frekuensi dan admin bisa menghapus pesan orang lain di ruangnya.
  - Kirim foto (dikecilkan di HP sampai 1600 px) dan pesan suara (🎤, sampai 3 menit).
  - Sekali lihat: foto, teks, dan pesan suara yang hanya bisa dibuka satu kali per penerima; pengirim melihat berapa orang sudah membuka. Di pesan pribadi, isinya langsung dihapus dari server setelah dibuka.
  - Media di `data/media/`, hanya bisa diambil oleh anggota ruang atau kedua pihak pesan pribadi; jenis file diperiksa dari isinya; batas 5 MB foto / 4 MB suara, 10 unggahan per menit; dihapus otomatis setelah 30 hari atau saat pesannya dihapus.
- **Tanda sinyal**: bar sinyal di avatar tiap orang (hijau bagus, kuning sedang, merah berkedip lemah) dan ping di profilnya. Dinilai dari ping ke server tiap 5 detik, suara yang gagal terkirim dari HP-nya, dan laporan pendengar bila suara orang itu tersendat. Orang yang sinyalnya lemah juga diberi tahu di HP-nya sendiri.
- **Fitur sosial** (dari Discord, Telegram, WhatsApp, Zello):
  - Balas pesan tertentu (kutipan bisa diketuk untuk melompat ke pesan aslinya), reaksi emoji 👍 ❤️ 😂 😮 😢 🙏 (satu orang satu reaksi).
  - @sebut nama dengan saran otomatis; yang disebut mendapat pemberitahuan dan notifikasi.
  - Sematkan pesan di ruang (pemilik frekuensi/admin), mode lambat (Umum bawaan 3 detik), bisukan bicara seseorang di ruang (chat tetap bisa).
  - Pesan pribadi: “sedang mengetik…” dan tanda ✓ terkirim / ✓✓ dibaca.
  - Status: Online, Sibuk, Jangan ganggu (tanpa notifikasi), Tak terlihat (tampak offline bagi teman).
- **Putar ulang suara**: setiap kali seseorang selesai bicara, muncul gelembung suara di chat dengan tombol ▶ Putar ulang. Rekaman disimpan sementara di HP pendengar saja (10 terakhir, maksimal 2 menit), tidak di server, dan hilang saat pindah ruang atau menutup halaman.
- **Mode bicara**: Tahan, Ketuk, atau **Otomatis** (lepas tangan): suara langsung terkirim saat ada suara di mikrofon, dengan pra-rekam 0,3 detik supaya awal kata tidak terpotong, berhenti setelah 0,9 detik diam, meter level dan pengatur kepekaan. Tombol bicara menjadi jeda/lanjut mikrofon. Disarankan memakai earphone.
- **Hapus dan tutup frekuensi**: pemilik bisa menghapus frekuensinya (semua orang dipindah ke Umum, riwayat dihapus, kode bisa dipakai lagi). Pengguna bisa melaporkan frekuensi (⚑). Admin memegang kendali penuh: daftar semua frekuensi di menu Kelola, bisa masuk walau dikunci/bersandi, dan bisa **menutup** frekuensi mana pun; kode yang ditutup admin tidak bisa dibuat lagi sampai admin membukanya (`data/rooms/_ditutup.json`).
- **Riwayat tersimpan**: chat Umum dan frekuensi (150 pesan terakhir) beserta pengaturan frekuensi (pemilik, kunci, sandi yang di-hash, daftar yang dikeluarkan) disimpan di `data/rooms/` setiap 5 detik dan saat server dimatikan. Frekuensi yang 7 hari tidak dipakai dihapus otomatis.
- Chat teks di setiap ruang (riwayat 150 pesan terakhir).
- Orang bisa mendaftar sendiri. Untuk menutup pendaftaran, jalankan dengan `-daftar=false` (akun lalu dibuat admin lewat menu Kelola).

## Menjalankan

    ./walkie -addr :8090 -data ./data

Saat pertama dijalankan, akun `admin` dibuat dengan sandi acak. Sandinya muncul di layar dan disimpan di
`data/admin-awal.txt`. Masuk, ganti sandi lewat menu **Akun**, lalu hapus berkas itu.

Pilihan:

- `-addr` alamat dengar, bawaan `:8090`
- `-data` folder data: akun dan sesi
- `-daftar` izinkan pendaftaran mandiri (bawaan `true`)
- `-media-gb` batas total penyimpanan foto/pesan suara dalam GB (bawaan 5)
- `-kontak` kontak admin untuk layanan notifikasi, misal `mailto:admin@rzk.biz.id`
- `-cert` dan `-key` untuk HTTPS langsung tanpa reverse proxy
- `-proxy=false` bila server tidak berada di belakang reverse proxy

## Wajib HTTPS

Browser hanya mengizinkan mikrofon di alamat `https://`. Pasang di belakang NPMplus:

1. Proxy Host baru, misalnya `walkie.smkibupakusari.sch.id` ke `http://IP-server:8090`
2. Aktifkan **Websockets Support**
3. Tab SSL: minta sertifikat Let's Encrypt, aktifkan **Force SSL**

## Layanan systemd (Linux)

    sudo useradd -r -s /usr/sbin/nologin walkie
    sudo mkdir -p /opt/walkie && sudo cp walkie-linux-amd64 /opt/walkie/walkie && sudo chown -R walkie /opt/walkie

/etc/systemd/system/walkie.service:

    [Unit]
    Description=Walkie
    After=network.target

    [Service]
    User=walkie
    WorkingDirectory=/opt/walkie
    ExecStart=/opt/walkie/walkie -addr 127.0.0.1:8090 -data /opt/walkie/data
    Restart=always

    [Install]
    WantedBy=multi-user.target

Lalu `sudo systemctl enable --now walkie` dan `sudo journalctl -u walkie` untuk melihat sandi admin pertama.
Bila NPMplus berada di mesin lain, ganti `127.0.0.1:8090` dengan `:8090` dan batasi port itu di firewall.

## Teknis

- Suara: mikrofon 16 kHz, dikodekan mu-law (16 KB/detik per pembicara), dikirim lewat WebSocket
- Suara dikompres Opus (±24 kbps, lewat WebCodecs) bila semua browser di ruang mendukung, selain itu mu-law 16 kHz (128 kbps). Penyangga suara di pendengar menyesuaikan diri dengan kualitas sinyal (120–600 ms) dan mengejar dengan memutar sedikit lebih cepat bila tertinggal.
- Semua orang boleh bicara bersamaan; tiap potongan suara diberi nomor pengirim dan dicampur di browser. Maksimal 2 menit sekali tekan.
- Batas: 60 orang per frekuensi, 6 pesan chat per 10 detik per orang, 5 pendaftaran per jam per alamat IP.
- Sandi disimpan dengan PBKDF2-SHA256, sesi 30 hari, login dibatasi 8 kali gagal per 10 menit per IP
- Build: `go build -o walkie .` (Go 1.24 atau lebih baru)


## Keamanan pemasangan

- **Jangan biarkan port 8090 terbuka ke jaringan.** Pengguna yang membuka `http://IP:8090` langsung melewati HTTPS. Bila NPMplus di mesin yang sama, jalankan `-addr 127.0.0.1:8090`. Bila NPMplus di LXC/VM lain, izinkan port 8090 hanya dari IP NPMplus, misalnya `ufw allow from <IP-NPMplus> to any port 8090` lalu `ufw deny 8090`.
- Header `X-Real-IP`/`X-Forwarded-For` hanya dipercaya bila permintaan datang dari alamat lokal/privat (NPMplus), dan yang dipakai adalah IP asli yang ditambahkan proxy, sehingga batas percobaan login tidak bisa diakali.
- Ganti sandi mengeluarkan semua perangkat lain; reset sandi oleh admin mengeluarkan semua perangkat akun itu.
- Batas: perintah websocket 20/detik per sambungan (yang membanjiri diputus), 3 pembicara bersamaan di Umum (admin dikecualikan), kuota media 150 MB per akun per hari.
