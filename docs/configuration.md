# 설정 가이드 (`config/config.json`)

Go-NVR은 실행 시 `-config` 플래그(기본 `/config/config.json`)로 설정 파일을 읽습니다.  
[`config/config.example.json`](../config/config.example.json)을 `config/config.json`으로 복사한 뒤 환경에 맞게 수정해 사용하세요.

---

## 예시 설정 (`cameras` 다중 카메라)

```json
{
  "server": {
    "listen_addr": ":5000"
  },
  "auth": {
    "enabled": true,
    "username": "admin",
    "password": "pbkdf2$210000$<salt_hex>$<hash_hex>",
    "session_hours": 24,
    "cookie_secure": false
  },
  "cameras": [
    {
      "id": "living_room",
      "name": "거실",
      "enabled": true,
      "host": "192.168.1.100",
      "rtsp_port": 554,
      "onvif_port": 2020,
      "user": "cam_user",
      "password": "your_camera_password",
      "main_path": "/stream1",
      "sub_path": "/stream2",
      "ptz_enabled": true,
      "ptz_invert_x": false,
      "ptz_invert_y": false
    },
    {
      "id": "front_door",
      "name": "현관",
      "enabled": true,
      "host": "192.168.1.101",
      "rtsp_port": 554,
      "onvif_port": 2020,
      "user": "cam_user",
      "password": "your_camera_password",
      "main_path": "/stream1",
      "sub_path": "/stream2",
      "ptz_enabled": false,
      "record_mode": "event",
      "person_only": true,
      "live_audio": false
    }
  ],
  "record": {
    "enabled": true,
    "mode": "continuous",
    "event_away_only": false,
    "dir": "/recordings",
    "segment_seconds": 600,
    "retention_days": 3,
    "audio_mode": "aac"
  },
  "detect": {
    "onvif_events": true,
    "pixel_motion": false,
    "person_only": false,
    "sensitivity": 0.03,
    "post_record_sec": 20
  },
  "notify": {
    "discord_webhook_url": "https://discord.com/api/webhooks/YOUR_ID/YOUR_TOKEN",
    "away_mode": false,
    "away_token": "your-long-random-secret-token",
    "person_only": false,
    "include_snapshot": true,
    "cooldown_sec": 30
  },
  "presence": {
    "enabled": true,
    "phones": ["192.168.1.50"],
    "check_interval_sec": 30,
    "away_after_sec": 180
  },
  "live_view": {
    "default_quality": "sub",
    "idle_stop_sec": 5,
    "audio_enabled": true
  }
}
```

> **단일 카메라 하위 호환**: 기존 `"camera": { ... }` 단일 객체 형식도 그대로 지원됩니다. `"cameras"` 배열이 비어 있을 때 `"camera"`를 자동으로 1번 카메라로 변환하며, 기존 `/recordings/YYYY-MM-DD/*.mp4` 폴더의 파일도 첫 번째 카메라에서 자동으로 함께 조회·재생·정리됩니다.

---

## 섹션별 설정 항목

### `server` / `auth`
| 섹션 | 키 | 기본값 | 설명 |
| :--- | :--- | :--- | :--- |
| `server` | `listen_addr` | `":5000"` | HTTP 서버 바인딩 주소 |
| `auth` | `enabled` | `true` | 로그인 인증 활성화 여부 |
| `auth` | `username` | `"admin"` | 로그인 아이디 |
| `auth` | `password` | `""` | 평문 또는 `pbkdf2$210000$...` 해시 (**해시 사용 권장**) |
| `auth` | `session_hours` | `24` | 세션 쿠키 유지 시간 |
| `auth` | `cookie_secure` | `false` | HTTPS(리버스 프록시) 환경이라면 `true` 권장 |

### `cameras[]`
| 키 | 기본값 | 설명 |
| :--- | :--- | :--- |
| `id` | 이름 기반 자동 | 영문/숫자/밑줄/하이픈 고유 식별자 (`_legacy`, `all` 예약어 자동 회피) |
| `name` | `"cam1"` | 웹 UI 및 디스코드 알림에 표시될 카메라 이름 |
| `enabled` | `true` | `false`로 지정하면 해당 카메라 비활성화 |
| `host`, `rtsp_port`, `onvif_port` | `554` / `2020` | 카메라 IP 및 포트 |
| `user`, `password` | `""` | RTSP/ONVIF 계정 (특수문자 자동 URL 인코딩) |
| `main_path`, `sub_path` | `/stream1`, `/stream2` | RTSP 스트림 경로 (`main_rtsp_url`, `sub_rtsp_url`로 전체 URL 직접 지정 가능) |
| `profile_token` | 자동 탐색 | ONVIF 미디어 프로필 토큰 |
| `ptz_enabled` | `true` | `false`면 UI에서 PTZ 카드 숨김 및 PTZ API 요청 시 `400` 반환 |
| `ptz_invert_x`, `ptz_invert_y` | `false` | PTZ 좌우/상하 축 반전 |
| `record_enabled`, `record_mode`, `record_dir`, `audio_mode` | 전역 상속 | 카메라별 녹화 개별 오버라이드 |
| `onvif_events`, `pixel_motion`, `person_only`, `sensitivity`, `post_record_sec` | 전역 상속 | 카메라별 감지 개별 오버라이드 |
| `live_audio` | 전역 상속 | 카메라별 라이브 오디오 개별 오버라이드 |

### `record` / `detect`
| 섹션 | 키 | 기본값 | 설명 |
| :--- | :--- | :--- | :--- |
| `record` | `enabled` | `true` | 녹화 기능 활성화 |
| `record` | `mode` | `"continuous"` | 초기 녹화 모드 (`"continuous"` 또는 `"event"`). 웹 UI 변경분은 `/config/state.json` 우선 적용 |
| `record` | `event_away_only` | `false` | `true`면 외출 중일 때만 감지 녹화 실행(재실 시 중지). 웹 UI 변경분은 `/config/state.json` 우선 적용 |
| `record` | `dir` | `"/recordings"` | 녹화 저장 루트 경로 (카메라별 `<dir>/<camera_id>/YYYY-MM-DD/` 저장) |
| `record` | `segment_seconds` | `600` | 상시 녹화 분할 길이 / 감지 녹화 최대 클립 길이(초) |
| `record` | `retention_days` | `3` | 녹화 보관 일수 (30분 주기 자동 삭제) |
| `record` | `audio_mode` | `"aac"` | `"aac"`(호환성 최고), `"copy"`, `"none"` |
| `detect` | `onvif_events` | `true` | 카메라 내장 ONVIF AI 이벤트 수신 (NAS CPU 부하 최소화) |
| `detect` | `pixel_motion` | `true` | 2fps `160x90` 흑백 픽셀 차분 감지 (ONVIF만으로 충분하면 `false` 권장) |
| `detect` | `person_only` | `false` | `true`면 사람(`person`) 감지 시에만 녹화 트리거 |
| `detect` | `sensitivity` | `0.03` | 픽셀 변화율 임계값 (`0.01 ~ 0.50`) |
| `detect` | `post_record_sec` | `20` | 마지막 감지 후 추가 녹화 유지 시간(초) |

### `notify` / `presence` / `live_view`
| 섹션 | 키 | 기본값 | 설명 |
| :--- | :--- | :--- | :--- |
| `notify` | `discord_webhook_url` | `""` | 디스코드 채널 웹훅 URL (비어 있으면 알림 비활성) |
| `notify` | `away_mode` | `false` | 초기 외출 모드 값 (이후 변경분은 `/config/state.json` 우선 적용) |
| `notify` | `away_token` | `""` | 외부 자동화(단축어/루틴)에서 `/api/notify/away` 호출용 비밀 토큰 |
| `notify` | `person_only` | `false` | `true`면 사람 감지 시에만 디스코드 알림 발송 |
| `notify` | `include_snapshot` | `true` | 알림 시 JPEG 스냅샷 첨부 여부 |
| `notify` | `cooldown_sec` | `30` | 카메라별 중복 알림 억제 시간(초) (단, 사람 감지는 움직임 쿨다운 우회) |
| `presence` | `enabled` | `false` | Wi-Fi 스마트폰 자동 재실/외출 감지 활성화 |
| `presence` | `phones` | `[]` | 감시할 스마트폰 고정 IP 또는 MAC 주소 목록 |
| `presence` | `check_interval_sec` | `30` | 확인 주기(초) |
| `presence` | `away_after_sec` | `180` | 응답 없음 지속 시 외출 모드로 전환할 유예 시간(초) |
| `live_view` | `default_quality` | `"sub"` | 기본 라이브 화질 (`"sub"` 또는 `"main"`) |
| `live_view` | `idle_stop_sec` | `5` | 마지막 시청자 종료 후 라이브 FFmpeg 종료 대기 시간(초) |
| `live_view` | `audio_enabled` | `true` | 라이브 오디오(AAC 변환) 활성화 여부 |

---

## 런타임 상태 영구 저장 (`/config/state.json`)

웹 UI나 API로 변경한 아래 상태는 `config.json`과 같은 폴더의 `state.json`에 원자적으로 저장됩니다.

- `away_mode`: 현재 외출 모드 상태 (`true` / `false`)
- `event_away_only`: 재실 시 감지 녹화 중지 여부 (`true` / `false`)
- `record_mode` / `record_modes`: 전체 및 카메라별 녹화 모드 (`"continuous"` / `"event"`)

컨테이너를 재시작하거나 새 이미지로 재빌드해도 `config.json`의 초기값보다 **`state.json`의 값이 우선 적용**됩니다.

> **Wi-Fi 자동 외출(`presence`) 팁**
> - 공유기 DHCP 설정에서 스마트폰에 **고정 IP를 할당**하는 것을 권장합니다.
> - MAC 주소 기반 ARP 조회(`/proc/net/arp`)까지 활용하려면 Docker에서 `network_mode: host` 사용을 고려하세요. (IP 기반 `ping` + TCP 프로브는 기본 bridge 모드에서도 LAN 통신이 허용되면 동작합니다.)

---

## 환경 변수 오버라이드

`config.json`의 값은 아래 환경 변수로 덮어쓸 수 있습니다.

- **서버/인증**: `NVR_CONFIG`, `NVR_LISTEN_ADDR`, `AUTH_ENABLED`, `AUTH_USERNAME`, `AUTH_PASSWORD`, `AUTH_SESSION_HOURS`, `AUTH_COOKIE_SECURE`
- **기본 카메라(1번)**: `CAM_NAME`, `CAM_HOST`, `CAM_RTSP_PORT`, `CAM_ONVIF_PORT`, `CAM_USER`, `CAM_PASSWORD`, `CAM_MAIN_PATH`, `CAM_SUB_PATH`, `CAM_MAIN_RTSP_URL`, `CAM_SUB_RTSP_URL`
- **녹화/감지**: `RECORD_DIR`, `RECORD_ENABLED`, `RECORD_MODE`, `RECORD_EVENT_AWAY_ONLY`, `RECORD_RETENTION_DAYS`, `RECORD_SEGMENT_SECONDS`, `RECORD_AUDIO_MODE`, `DETECT_PERSON_ONLY`
- **알림/라이브**: `DISCORD_WEBHOOK_URL`, `DISCORD_PERSON_ONLY`, `DISCORD_COOLDOWN_SEC`, `LIVE_AUDIO_ENABLED`
