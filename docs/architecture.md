# 시스템 아키텍처 & 파일 구조

Go-NVR은 외부 서드파티 Go 패키지 없이 **Go 표준 라이브러리 + FFmpeg**만으로 구성된 단일 정적 바이너리입니다.

---

## 전체 아키텍처

```mermaid
---
config:
  flowchart:
    padding: 18
    wrappingWidth: 300
  themeVariables:
    fontFamily: "'Malgun Gothic', 'Apple SD Gothic Neo', 'Noto Sans KR', sans-serif"
    fontSize: "13px"
---
flowchart LR
    subgraph Cameras["IP Cameras (Tapo / ONVIF)"]
        RTSP_M["RTSP Main Streams"]
        RTSP_S["RTSP Sub Streams"]
        ONVIF_S["ONVIF Service<br/>(PTZ & PullPoint)"]
    end

    subgraph GoNVR["Go-NVR Single Binary (Go 1.27.5)"]
        MAIN["main.go<br/>(HTTP Server & Wiring)"]
        AUTH["internal/auth<br/>(PBKDF2 & Session)"]
        STATE["internal/state<br/>(Atomic state.json)"]
        ONVIF_C["internal/onvif<br/>(SOAP Client)"]
        REC["internal/recorder<br/>(FFmpeg Copy)"]
        LIVE["internal/stream<br/>(On-Demand fMP4 Hub)"]
        DET["internal/detect<br/>(ONVIF + 2fps Diff)"]
        NOTI["internal/notify<br/>(Discord + Per-Cam Cooldown)"]
        PRES["internal/presence<br/>(LAN IP/MAC Probe)"]
        WEB["web/static/index.html<br/>(go:embed SPA)"]
    end

    subgraph Storage["Volumes & External"]
        DISK["/recordings/{camera_id}<br/>YYYY-MM-DD/*.mp4"]
        STATEF["/config/state.json"]
        DISCORD["Discord Webhook"]
        PHONE["Home Wi-Fi Phones"]
        BROWSER["Web Browser (MSE Player)"]
    end

    RTSP_M -->|"FFmpeg -c:v copy"| REC
    REC --> DISK
    RTSP_M -->|"On-Demand fMP4"| LIVE
    RTSP_S -->|"On-Demand fMP4"| LIVE
    RTSP_S -->|"2fps 160x90 (Optional)"| DET
    RTSP_S -->|"1-Frame JPEG Snapshot"| NOTI

    ONVIF_S <-->|"PTZ & PullPoint Events"| ONVIF_C
    ONVIF_C -->|"person / motion"| DET
    DET -->|"TriggerEvent (away-only gated)"| REC
    DET -->|"Notify"| NOTI
    NOTI <--> STATE
    REC <--> STATE
    STATE <--> STATEF
    NOTI -->|"Embed + Snapshot"| DISCORD

    PHONE -.->|"ICMP / TCP RST / ARP"| PRES
    PRES -->|"Auto setAway"| MAIN

    BROWSER <-->|"HTTP + MSE fMP4"| AUTH
    AUTH --> MAIN
    MAIN --> WEB
    MAIN <--> LIVE
    MAIN <--> ONVIF_C
    MAIN <--> REC
    MAIN <--> NOTI
```

---

## 핵심 데이터 흐름

1. **카메라별 녹화 파이프라인**: `internal/recorder`가 각 카메라의 메인 RTSP 스트림을 FFmpeg `-c:v copy`로 받아 재인코딩 없이 `/recordings/<camera_id>/YYYY-MM-DD/` 아래 MP4로 기록합니다. 첫 번째 카메라는 기존 루트 `/recordings/YYYY-MM-DD/` 레거시 폴더도 `_legacy/` 접두어로 함께 읽고 정리합니다.
2. **온디맨드 라이브 파이프라인**: 브라우저가 `/api/live/stream?camera=<id>&quality=sub|main`에 연결되면 해당 카메라의 `internal/stream.Hub`가 FFmpeg를 기동하고, 출력되는 fMP4 박스(`ftyp`, `moov`, `moof`, `mdat`)를 파싱해 다중 시청자에게 Fan-out합니다. 시청자가 0명이 되면 `idle_stop_sec` 후 FFmpeg를 자동 종료합니다.
3. **감지 → 녹화/알림 파이프라인**: `internal/detect`가 ONVIF PullPoint AI 이벤트(및 선택적 2fps 픽셀 차분)를 수신하면, `event_away_only` 조건(`!event_away_only || away`)을 만족할 때 `rec.TriggerEvent(kind)`를 호출하고 동시에 `discord.Notify(...)`로 카메라별 쿨다운이 적용된 알림을 전송합니다.
4. **자동 재실/외출 파이프라인**: `internal/presence`가 주기적으로 스마트폰 IP/MAC을 확인해 상태가 바뀔 때 `app.setAway(away)`를 호출합니다. `event_away_only`가 켜진 상태에서 재실(`away=false`)로 전환되면 진행 중인 감지 녹화 클립도 즉시 안전하게 종료됩니다.
5. **상태 영구 저장**: `internal/state.Store`가 `away_mode`, `event_away_only`, `record_modes`를 `/config/state.json`에 원자적으로 기록해 컨테이너 재시작/재빌드 후에도 유지됩니다.

---

## 디렉터리 구조

```text
go-nvr/
├── .github/workflows/
│   └── docker-publish.yml   # GitHub Actions 테스트 + 멀티 아키텍처 GHCR 자동 빌드/푸시
├── Dockerfile               # BuildKit 멀티 아키텍처 빌드 (golang:1.27.5-alpine -> alpine:3.25 + ffmpeg)
├── LICENSE                  # MIT 라이선스
├── docker-compose.yaml      # Docker Compose 배포 예시
├── go.mod                   # Go 1.27.5 모듈 (외부 서드파티 의존성 0개)
├── main.go                  # 진입점, 다중 카메라 조립(nvrApp), HTTP 라우터, Graceful Shutdown
├── main_test.go             # 목 ONVIF/Discord 서버 기반 통합 테스트
├── config/
│   └── config.example.json  # 공개용 다중 카메라 설정 예시 (config.json은 .gitignore 제외)
├── docs/
│   ├── api.md               # HTTP API 명세 및 외부 자동화 예시
│   ├── architecture.md      # 아키텍처, 데이터 흐름, 파일별 역할
│   ├── configuration.md     # 설정 키, state.json, 환경 변수 가이드
│   └── deployment.md        # Docker / NAS 배포 및 GHCR 자동 빌드 안내
├── internal/
│   ├── auth/auth.go         # PBKDF2 해싱/검증, 세션 쿠키, IP 브루트포스 차단, 보안 헤더
│   ├── config/
│   │   ├── config.go        # 다중/단일 설정 로드, ID 정규화, 개별 오버라이드, 환경 변수
│   │   └── config_test.go
│   ├── detect/detector.go   # ONVIF PullPoint + 초경량 2fps 픽셀 차분 감지기
│   ├── notify/discord.go    # 디스코드 웹훅, 스냅샷 캡처, 카메라별 쿨다운
│   ├── onvif/ptz.go         # 순수 Go ONVIF SOAP 클라이언트 (WS-Security, PTZ, 이벤트)
│   ├── presence/presence.go # 스마트폰 LAN 접속 감지(Ping/TCP RST/ARP)
│   ├── recorder/
│   │   ├── recorder.go      # 카메라별 상시/이벤트 녹화기, 레거시 루트 호환, 보관 정리
│   │   └── recorder_test.go
│   ├── state/
│   │   ├── store.go         # 외출/재실 감지녹화/카메라별 녹화 모드 원자적 영구 저장소
│   │   └── store_test.go
│   └── stream/live.go       # 온디맨드 fMP4 스트리밍 허브 및 Fan-out
└── web/
    ├── embed.go             # static/* 바이너리 내장 (//go:embed)
    └── static/index.html    # 그리드/단일 MSE 라이브, PTZ, 24시간 모바일 타임라인 단일 SPA
```

---

## 파일별 상세 역할

| 파일 경로 | 주요 역할 |
| :--- | :--- |
| `main.go` | `-config`, `-hash-password` CLI 플래그 처리, 카메라별 `cameraUnit` 생성, `event_away_only` 게이팅, `/api/*` 핸들러 및 정상 종료 |
| `internal/auth/auth.go` | `pbkdf2$210000$<salt>$<hash>` 생성/검증, 상수 시간 비교, 메모리 세션 GC, 5회 실패 시 10분 잠금(429), 보안 헤더 |
| `internal/config/config.go` | `cameras[]` 및 레거시 `camera` 통합 로드, 안전한 고유 ID 생성, `Effective*` 오버라이드, RTSP URL 생성 |
| `internal/state/store.go` | `away_mode`, `event_away_only`, `record_modes` 원자적 저장/복원(`tmp` → `rename`) |
| `internal/onvif/ptz.go` | WS-Security `PasswordDigest`, 시계 오차 보정, PTZ 이동/프리셋, PullPoint AI 이벤트 구독 |
| `internal/recorder/recorder.go` | `-c:v copy` 상시/감지 녹화, `StopEvent()` 안전 종료, 30분 주기 정리, 레거시 루트 격리 호환 |
| `internal/stream/live.go` | 250ms fMP4 파싱, H.264/AAC 코덱 문자열 자동 감지, 다중 시청자 브로드캐스트, 유휴 자동 종료 |
| `internal/detect/detector.go` | ONVIF 하드웨어 AI 이벤트 + 선택적 2fps `160x90` 흑백 프레임 차분 결합 |
| `internal/notify/discord.go` | JPEG 스냅샷 `multipart/form-data` 전송, 카메라별 독립 쿨다운, 사람 감지 우선 우회 |
| `internal/presence/presence.go` | ICMP `ping`, TCP RST 프로브(`62078/5353/80`), `/proc/net/arp` 조회(오류 처리 포함) |
| `web/static/index.html` | 외부 프레임워크 없는 단일 SPA. 다중 카메라 그리드/단일 보기, `MSELivePlayer`, 모바일 24시간 이동 막대, 다크/화이트 테마 |
