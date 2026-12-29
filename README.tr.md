[English](README.md) | **Türkçe**

# multiagent

Terminal kodlama agent'larını tek bir orchestrator altında paralel çalıştıran Go aracı.
Bir planlayıcı görevi alt görevlere böler, alt görevler Claude Code, Codex CLI ve Antigravity CLI
üzerinde bağımlılık sırasına göre çalışır, sonunda tek bir rapor üretilir.

```
görev → planlayıcı → alt görevler (DAG) → agent'lar (paralel) → doğrulama → rapor
```

## Özellikler

- **Planlama:** planlayıcı görevi `depends_on` içeren alt görevlere böler. Bağımsız olanlar paralel çalışır,
  bağımlı olanlar öncekilerin çıktısını prompt'unda alır.
- **Birden fazla hesap:** rate limitler hesap başına izlenir. Bir hesap limite takılınca iş, deneme hakkı
  harcamadan başka hesaba ya da provider'a kayar.
- **Circuit breaker ve bütçe:** limit ya da art arda hata gören hesap dinlenmeye alınır. Toplam maliyet ve
  token için üst sınır konabilir.
- **Doğrulama adımı:** her alt görevden sonra harness kendi komutunu (ör. `go test ./...`) çalıştırır.
  Başarısız olursa çıktı aynı agent'a, aynı oturuma geri gönderilir.
- **Komut izinleri tek yerden:** izinli kabuk komutları config'de bir kez tanımlanır, her CLI'ın kendi
  izin mekanizmasına çevrilir.
- **TUI ve headless mod:** canlı izleme için terminal arayüzü, script'ler için `run` komutu.

## Gereksinimler

- Go 1.24.7 veya üstü
- Kullanılacak CLI'lar kurulu ve giriş yapılmış olmalı:

| Provider | Binary | Giriş |
|---|---|---|
| `claude` | `claude` | `claude` çalıştırıp giriş yap |
| `codex` | `codex` | `codex login` |
| `antigravity` | `agy` | `agy` çalıştırıp giriş yap |

Hepsinin kurulu olması gerekmez; kullanmadığını config'de `enabled: false` yap.

## Kurulum

```sh
git clone https://github.com/AhmetcanOgz/multiagent.git
cd multiagent
go build -o multiagent ./cmd/multiagent
./multiagent init     # örnek multiagent.yaml oluşturur
./multiagent check    # config'i ve CLI'ları doğrular
```

Klonlamadan kurmak için:

```sh
go install github.com/AhmetcanOgz/multiagent/cmd/multiagent@latest
```

## Kullanım

```sh
./multiagent                       # TUI
./multiagent run "görev"           # arayüzsüz: log stderr'e, rapor stdout'a
./multiagent run -v "görev"        # araç çağrılarını ve komutları da logla
./multiagent -config baska.yaml    # farklı config dosyası
```

### Canlı ofis

`-web` ile harness, agent'ların o an ne yaptığını tarayıcıda küçük bir piksel ofis olarak gösterir:

```sh
./multiagent -web                  # TUI ile birlikte, http://127.0.0.1:7777
./multiagent -web run "görev"      # headless modda da çalışır
```

Her worker bir masada oturur; okurken, yazarken, komut çalıştırırken, doğrulama beklerken ya da limit
molasındayken ne yaptığı konuşma balonunda görünür. Planlayıcı görevleri beyaz tahtaya yapışkan not olarak
asar. Sayfa salt okunurdur, görevler yine terminalden verilir. Adres `-web-addr` ile değişir.
Agent çalıştırmadan görmek için `http://127.0.0.1:7777/?demo` adresini aç.

TUI tuşları: `enter` görev gönder, `tab` Log ve Report arasında geç, `ctrl+n` / `ctrl+p` görev seç,
`ctrl+x` seçili görevi iptal et, `ctrl+c` çık.

Görevin başına önek koyarak planlamayı yönlendirebilirsin:

- `plan: ...` görev kısa olsa da planlayıcıyı çalıştırır.
- `single: ...` görevi bölmeden tek agent'a verir (eski `tek:` öneki de çalışır).

Önek yoksa `planner.min_words` kelimeden kısa, tek satırlık ve numaralı madde içermeyen görevler
planlayıcıya gitmez.

## Konfigürasyon

Ayarlar çalışma dizinindeki `multiagent.yaml` dosyasından okunur. Tüm alanlar opsiyoneldir;
açıklamalı tam şablon [cmd/multiagent/example.yaml](cmd/multiagent/example.yaml) dosyasındadır.

```yaml
workdir: ~/projelerim/bir-repo      # agent'ların çalışacağı dizin
verify: go test ./...               # her alt görevden sonra çalışan doğrulama

commands:                           # izinli kabuk komutu önekleri
  allow: [ls, cat, grep, go, gofmt, git status, git diff]
  deny: [sudo]

planner:
  provider: claude                  # none: görev bölünmez

providers:
  claude:
    agents: 2
    extra_args: [--permission-mode, acceptEdits]
  codex:
    agents: 1
    extra_args: [--sandbox, workspace-write]
  antigravity:
    agents: 1
    extra_args: [--mode, accept-edits]
```

### Komut izinleri

`commands` listesi kelime bazında önek eşleşmesiyle çalışır: `go` kuralı `go test ./...` komutuna izin verir,
`gofmt` komutuna vermez. Liste her provider'a farklı uygulanır:

| Provider | Nasıl uygulanır |
|---|---|
| `claude` | `--allowedTools` ve `--disallowedTools` flag'leri olarak verilir |
| `antigravity` | Açılışta `~/.gemini/antigravity-cli/settings.json` dosyasıyla eşitlenir |
| `codex` | Etkilenmez; sandbox ile sınırlanır (çalışma dizini dışına yazamaz, ağ kapalı) |

Antigravity'nin ayar dosyası bütün projelerinde ortaktır. `commands` bölümü yoksa harness bu dosyaya dokunmaz;
açıkça boş yazılan liste (`allow: []`) daha önce eklediği kuralları siler.

Liste ayrıca Claude ve Antigravity agent'larına prompt'ta bildirilir.

İzin listesi bir sandbox değildir. `python`, `go run`, `dotnet test` gibi komutlar izinliyse agent'ın
çalıştırdığı kod listeyle sınırlanmaz. Agent'ların çalıştığı dizinde gerçek veritabanına giden bağlantı
bilgisi bulundurma.

### Birden fazla hesap

Claude ve Codex için her hesap ayrı bir dizinde giriş yapar ve `home:` ile tanımlanır:

```yaml
providers:
  claude:
    accounts:
      - name: kisisel
        home: ~/.claude-kisisel     # ilk kurulum: CLAUDE_CONFIG_DIR=~/.claude-kisisel claude
      - name: is
        home: ~/.claude-is
```

Antigravity tek hesapla çalışır. Birden fazla hesap kullanmadan önce sağlayıcının şartlarını kontrol et.

## Mimari

| Paket | Görev |
|---|---|
| `internal/cli` | Her CLI'ı görev başına bir kez headless JSON modunda çalıştırır, event'leri ortak modele çevirir |
| `internal/pool` | Lane (provider ve hesap) ile worker slot'larını yönetir |
| `internal/limits` | Hesap bazlı circuit breaker ve genel bütçe |
| `internal/orchestrator` | Planlama, DAG zamanlama, failover, doğrulama, rapor |
| `internal/config` | YAML okuma, varsayılanlar, doğrulama |
| `internal/tui` | Terminal arayüzü |
| `internal/web` | Tarayıcıdaki canlı ofis görünümü |
| `internal/testutil/fakecli` | Testler için üç CLI'ın formatını konuşan sahte CLI |

CLI'lar etkileşimli modda TTY bekledikleri için uzun yaşayan process olarak sürülmez. Her tur ayrı bir
process'tir; konuşma sürekliliği oturum kimliği ve resume ile sağlanır.

## Geliştirme

```sh
go test -race ./...
```

Testler sahte CLI kullanır, gerçek hesap gerekmez.

## Bilinen sınırlar

- Antigravity headless modda onay soramaz: izin listesinde olmayan bir komut turu keser. Harness aynı
  oturuma dönüp agent'tan başka yol denemesini ister, ama bir deneme hakkı harcanır.
- Antigravity aynı büyüklükteki işlerde Claude'a göre belirgin şekilde daha çok token harcar.
- Codex sandbox'ında ağ kapalı olduğu için yeni paket indirilemez. Gerekirse `extra_args` içine
  `-c sandbox_workspace_write.network_access=true` eklenir.
- Claude abonelikte de API eşdeğeri maliyet raporlar; bu tutar faturalanmaz.

## Lisans

[MIT](LICENSE)
