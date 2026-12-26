# Self-hosted Temp Mail

![Go](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go) ![License](https://img.shields.io/badge/license-MIT-green)

개인 서버에서 직접 운영하는 수신 전용 임시 이메일 서비스입니다.

> Self-hosted, receive-only temporary email service built with Go, SQLite, and an embedded SMTP server.

## 주요 기능 · Features

- 무작위 임시 메일함 발급 / Instant disposable mailbox creation
- 생성 시 10분, 1시간, 24시간, Lifetime 선택 / Selectable retention on creation
- 개별 메일 삭제(연결된 첨부파일 포함) / Delete individual messages with their attachments
- TTL 만료 및 백그라운드 자동 삭제 / Automatic TTL cleanup
- 비밀번호 기반 보존·복원 / Password-protected preservation and restore
- 도메인 여러 개 추가, DNS 설정 안내와 연결 점검 / Multiple domains with a guided DNS setup and checks
- 내장 SMTP 수신 서버 / Embedded receive-only SMTP server
- MIME 본문·HTML·첨부파일 파싱 / MIME body, HTML, and attachment parsing
- 메일 목록과 개별 상세 보기 / Inbox list and individual message view
- 서버 및 브라우저 HTML 정화 / Server- and browser-side HTML sanitization
- WebSocket 실시간 알림 / Real-time WebSocket notifications
- SQLite 단일 파일 저장소 / Single-file SQLite storage

## 빠른 시작 · Quick start

공인 IP가 있는 서버, 도메인, Docker가 필요합니다. / You need a server with a public IP, a domain, and Docker.

```bash
git clone https://github.com/Churious/tempmail
cd tempmail
docker compose up -d --build
```

`http://서버주소:7200/`에 접속해 도메인과 관리자 비밀번호를 입력하세요. 나머지는 화면에서 안내합니다.

1. 등록할 `A`, `MX` 레코드를 DNS 업체에 입력할 형태 그대로 보여줍니다. 이미 다른 메일 서비스를 쓰는 도메인이면 미리 경고합니다.
2. 서버와 클라우드 보안 그룹에서 인바운드 TCP 25를 허용합니다. 일부 클라우드 사업자와 ISP는 별도로 차단하므로 제한 해제가 필요합니다.
3. **확인하기**를 누르면 DNS와 25번 포트를 점검합니다.
4. 테스트 주소로 메일을 보내 도착하면 설정이 끝납니다.

도메인은 상단의 **Domains**에서 몇 개든 추가할 수 있습니다. / Open `http://your-server:7200/`, enter your domain, and follow the on-screen DNS guide. Add more domains any time from **Domains**.

> 설치한 뒤 바로 접속해 관리자 비밀번호를 정하세요. 먼저 접속한 사람이 정할 수 있습니다. 미리 정하려면 `ADMIN_PASSWORD`를 설정하세요.

운영 환경에서는 웹 포트 7200을 그대로 공개하지 말고 HTTPS 리버스 프록시 뒤에 두는 것을 권장합니다. 프록시는 `/ws/`의 WebSocket 업그레이드도 전달해야 합니다. SMTP 포트 25는 HTTP 리버스 프록시가 아닌 서버로 직접 연결되어야 합니다. 자세한 내용은 [Deployment Guide](docs/DEPLOYMENT.md)를 참고하세요.

## 보존 시간과 복원 · Retention and recovery

- `10m`, `1h`, `24h` 메일함은 지정 시간이 지나면 자동 삭제됩니다.
- `lifetime`으로 바로 생성한 메일함은 자동 만료되지 않지만 복원 비밀번호가 설정되지 않습니다. 인증 토큰은 서버 메모리에만 있으므로 서버 재시작, 브라우저 저장소 삭제 또는 토큰 유실 후에는 데이터가 남아 있어도 다시 접근할 수 없습니다.
- 임시 메일함에서 **영구 보존**을 실행하고 비밀번호를 설정한 경우에만 `POST /api/v1/mailboxes/restore`로 새 인증 토큰을 발급받을 수 있습니다. 복원 API 사용법은 [API Reference](docs/API.md)를 참고하세요.

## 환경변수 · Environment variables

| Variable | Default | Description |
| --- | --- | --- |
| `DOMAIN` | - | 웹에서 추가하는 대신 고정할 도메인, 쉼표로 여러 개 / Domains to pin, comma separated |
| `ADMIN_PASSWORD` | - | 관리자 비밀번호. 설정하면 웹에서 정한 비밀번호보다 우선 / Overrides the password set in the web UI |
| `PUBLIC_IP` | 자동 감지 | DNS 안내에 쓸 서버 공인 IP / Public IP shown in the DNS guide |
| `DB_PATH` | `./data/tempmail.db` | SQLite 경로 / SQLite path |
| `ATTACHMENT_DIR` | `./data/attachments` | 첨부파일 경로 / Attachment path |
| `DEFAULT_TTL_HOURS` | `1` | 생성 요청에서 `retention`을 생략했을 때 적용할 TTL(양의 정수, 시간 단위) |
| `MAX_STORAGE_MB` | `1024` | 전체 메일 저장 한도 / Total mail storage |
| `MAX_MAILBOX_MB` | `100` | 메일함 하나의 저장 한도 / Storage per mailbox |
| `MAX_MAILBOXES` | `1000` | 동시에 유지할 메일함 개수 / Active mailboxes |
| `HTTP_ADDR` | `:8080` | HTTP listen address |
| `SMTP_ADDR` | `:25` | SMTP listen address |

## 프로젝트 구조 · Project layout

```text
cmd/tempmail/   application entrypoint
web/            static frontend
docs/           API and operations docs
Dockerfile      container image
docker-compose.yml
```

## 개발 · Development

```bash
go mod download
go build ./cmd/tempmail
go test ./...
```

`web/index.html`이나 `web/app.js`에서 Tailwind 클래스를 바꾸면 CSS를 다시 만드세요. / Rebuild the CSS after changing Tailwind classes:

```bash
npx tailwindcss@3.4.19 -c tailwind.config.js -i tailwind.src.css -o web/tailwind.css --minify
```

SQLite 드라이버는 순수 Go로 빌드되므로 로컬에 GCC가 필요하지 않습니다.

## 운영 주의사항 · Production notes

- 클라우드 사업자와 ISP의 TCP/25 제한을 해제해야 외부 메일을 받을 수 있습니다.
- `./data`에는 메일 데이터가 저장되므로 백업 및 접근 권한 정책을 적용하세요.
- DNS 점검은 `1.1.1.1`과 `8.8.8.8`에 도메인을 조회합니다. 접속 주소로 공인 IP를 알 수 없으면 `checkip.amazonaws.com` 또는 `api.ipify.org`에 요청하며, `PUBLIC_IP`를 설정하면 요청하지 않습니다.
- 메일함 생성에는 로그인이 필요 없습니다. 혼자 쓰려면 웹 UI 접근을 프록시나 방화벽에서 제한하세요.
- 수신 전용 서비스이며 외부 메일 릴레이를 제공하지 않습니다.
- 웹 UI에 필요한 스크립트와 스타일은 모두 저장소에 포함되어 있어 외부 CDN에 접속하지 않습니다.
- 메일 속 외부 이미지는 기본으로 차단하며, 메일마다 **이미지 표시**를 눌러 볼 수 있습니다.
- 요청 횟수는 IP별로 제한합니다. 리버스 프록시는 `X-Forwarded-For`를 전달해야 하며, 그러지 않으면 모든 사용자가 한 사람으로 계산됩니다.
- 저장 용량이나 메일함 개수가 한도에 도달하면 새 메일이나 새 메일함을 거부합니다. 환경변수로 조정하세요: `MAX_STORAGE_MB`, `MAX_MAILBOX_MB`, `MAX_MAILBOXES`.

## 문서 · Documentation

- [API Reference](docs/API.md)
- [Deployment Guide](docs/DEPLOYMENT.md)
- [Contributing](CONTRIBUTING.md)
- [Security Policy](SECURITY.md)
- [License](LICENSE)
