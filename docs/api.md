# HTTP API 명세

다중 카메라 환경에서 카메라별 엔드포인트는 쿼리 파라미터 `?camera=<id>` 또는 JSON 본문의 `"camera_id": "<id>"`로 대상 카메라를 지정합니다.  
생략하면 첫 번째 활성 카메라가 선택되며, 존재하지 않는 ID를 지정하면 HTTP `404`를 반환합니다.

---

## 엔드포인트 목록

| 인증 방식 | 메서드 및 경로 | 설명 |
| :--- | :--- | :--- |
| 공개 | `GET /` | 내장된 웹 SPA (`web/static/index.html`) 제공 |
| 공개 | `GET /api/auth/me` | 현재 인증 상태 및 사용자명 조회 |
| 공개 | `POST /api/auth/login` | 로그인 (`{"username":"...","password":"..."}`) 및 세션 쿠키 발급 |
| 공개 | `POST /api/auth/logout` | 로그아웃 및 세션 쿠키 폐기 |
| 세션 쿠키 | `GET /api/status?camera=<id>` | 전체 카메라 상태(`cameras`), `event_away_only`, 메모리/총 용량 및 선택 카메라의 하위 호환 필드 조회 |
| 세션 쿠키 | `POST /api/recorder/mode` | 녹화 모드 실시간 전환 및 영구 저장 (`{"camera_id":"<id\|all>","mode":"continuous\|event"}`) |
| 세션 쿠키 | `GET \| POST /api/recorder/away-only` | 재실 시 감지 녹화 중지(`event_away_only`) 조회/전환 및 영구 저장 |
| 세션 쿠키 | `POST /api/notify/test?camera=<id>` | 지정 카메라(또는 기본 카메라) 디스코드 테스트 알림(+ 스냅샷) 즉시 발송 |
| 세션 쿠키 | `GET /api/live/stream?camera=<id>&quality=sub\|main` | 지정 카메라의 온디맨드 fMP4 라이브 스트림 수신 |
| 세션 쿠키 | `POST /api/ptz/move` | PTZ 이동 명령 (`camera_id`, `x`, `y`, `zoom`, `duration_ms`). `ptz_enabled: false`면 `400` 반환 |
| 세션 쿠키 | `POST /api/ptz/stop` | PTZ 이동 정지 (`camera_id` 지정 가능) |
| 세션 쿠키 | `GET /api/ptz/presets?camera=<id>` | 지정 카메라의 저장 프리셋 목록 조회 |
| 세션 쿠키 | `POST /api/ptz/preset/goto` | 지정 카메라의 프리셋 위치로 이동 (`camera_id`, `token`) |
| 세션 쿠키 | `GET /api/recordings?camera=<id>&date=YYYY-MM-DD` | 지정 카메라의 타임라인 클립 목록 조회 |
| 세션 쿠키 | `GET \| HEAD \| DELETE /api/recordings/file/<path>?camera=<id>` | 개별 녹화 MP4 스트리밍(Range 지원), 다운로드(`&download=1`), 삭제 |
| 세션 쿠키 또는 `away_token` | `GET \| POST /api/notify/away` | 외출 모드 조회 및 전환 (`{"away":true}` / `{"away":false}`) |

---

## 주요 요청 예시

### 1. 전체 카메라 녹화 모드 일괄 전환
```bash
curl -X POST http://<NAS_IP>:5050/api/recorder/mode \
  -b cookies.txt \
  -H "Content-Type: application/json" \
  -d '{"camera_id":"all","mode":"event"}'
```

### 2. 재실 시 감지 녹화 중지 토글
```bash
curl -X POST http://<NAS_IP>:5050/api/recorder/away-only \
  -b cookies.txt \
  -H "Content-Type: application/json" \
  -d '{"event_away_only":true}'
```

### 3. 외부 자동화(단축어/루틴/Home Assistant) 외출 모드 제어
`config.json`의 `notify.away_token`을 설정하면 로그인 세션 없이 `Authorization: Bearer <TOKEN>` 또는 `X-Away-Token: <TOKEN>` 헤더로 호출할 수 있습니다.

```bash
# 외출 모드 켜기
curl -X POST http://<NAS_IP>:5050/api/notify/away \
  -H "Authorization: Bearer your-long-random-secret-token" \
  -H "Content-Type: application/json" \
  -d '{"away":true}'

# 재실 모드로 복귀 (event_away_only=true면 진행 중인 감지 녹화도 함께 종료)
curl -X POST http://<NAS_IP>:5050/api/notify/away \
  -H "Authorization: Bearer your-long-random-secret-token" \
  -H "Content-Type: application/json" \
  -d '{"away":false}'
```
