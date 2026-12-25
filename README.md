# Go-NVR

시놀로지 NAS 등 저사양 서버에서 **30~60MB 수준의 메모리와 1% 미만의 CPU**로 동작하는 순수 Go(Go 1.27.5, 외부 의존성 0개) 초경량 다중 CCTV NVR입니다.

TP-Link Tapo 등 RTSP/ONVIF 지원 IP 카메라와 연동해 다중 실시간 라이브 뷰, PTZ 제어, 상시/감지 녹화, 모바일 친화적 24시간 타임라인, 디스코드 스냅샷 알림, 집 Wi-Fi 기반 자동 외출 모드 전환까지 단일 바이너리로 제공합니다.

---

## 왜 Go-NVR인가?

| 항목 | 일반 풀스택 NVR (예: Frigate) | Go-NVR |
| :--- | :--- | :--- |
| **메모리 사용량** | ~1.5 ~ 2.0 GB | **~30 ~ 60 MB** (`mem_limit: 192m` 충분) |
| **평상시 CPU** | 지속적 디코딩/추론 부하 | **< 1%** (비디오 무손실 복사 `-c:v copy`) |
| **외부 Go 패키지** | 다수 | **0개** (Go 표준 라이브러리 + FFmpeg만 사용) |
| **실시간 스트리밍** | 상시 중계 프로세스 유지 | **온디맨드** (시청자 없으면 0% CPU, 자동 종료) |
| **AI 감지 방식** | 서버 측 디코딩 + 추론 | **카메라 내장 ONVIF AI 이벤트** + 선택적 2fps 픽셀 차분 |
| **배포 형태** | 다중 서비스/런타임 | **단일 정적 바이너리** (`go:embed` 웹 UI 내장, `alpine:3.25`) |

---

## 주요 기능

- **다중 카메라(Multi-CCTV) 지원**: `cameras` 배열로 여러 대 연결, 2대 이상 시 **전체 보기(그리드) / 단일 보기** 전환 및 카메라별 독립 녹화·감지·PTZ·쿨다운 (기존 단일 `camera` 설정 100% 하위 호환)
- **온디맨드 라이브 뷰 (fMP4 + MSE)**: 시청자가 없을 때 FFmpeg 자동 종료, 다중 접속 시 단일 RTSP Fan-out, `Sub`/`Main` 화질 전환, 오디오(AAC) 지원
- **ONVIF PTZ 원격 제어**: 방향키 D-pad/키보드 조작, 속도 조절, 축 반전, 프리셋 조회/이동
- **듀얼 녹화 & 재시작 상태 유지**: 상시(`continuous`) / 감지(`event`) 실시간 전환, **재실 시 감지 녹화 중지(`event_away_only`)**, `/config/state.json` 영구 저장(재빌드 후에도 유지), 보관 기간 자동 정리
- **24시간 타임라인 & 모바일 이동 막대**: 24시간/6시간/1시간 줌, 모바일 24시간 미리보기 드래그/탭 이동 막대, 화면 폭별 눈금 자동 조정, 배속 재생(`1x~8x`), 연속 재생 및 다운로드/삭제
- **이중 감지 & 디스코드 스냅샷 알림**: ONVIF 하드웨어 AI + 선택적 2fps 픽셀 차분, 외출 모드 기반 스냅샷 알림, Wi-Fi 스마트폰 자동 재실/외출 감지(`presence`)
- **보안 & 테마**: PBKDF2-HMAC-SHA256(210,000회), 브루트포스 잠금, HttpOnly 세션 쿠키, 다크/화이트 테마

---

## 빠른 시작

GitHub Actions로 빌드된 멀티 아키텍처(`linux/amd64`, `linux/arm64`) 이미지(`ghcr.io/ttukttakttukttak/go-nvr:latest`)를 바로 받아 실행할 수 있습니다.

```bash
# 1. 설정 파일 복사 및 수정 (카메라 IP/계정, 웹훅 등)
cp config/config.example.json config/config.json

# 2. (선택) 비밀번호 PBKDF2 해시 생성 후 config/config.json의 auth.password에 반영
docker compose run --rm go-nvr -hash-password "원하는_비밀번호"

# 3. 실행 (최신 이미지로 업데이트할 때는 pull 후 up)
docker compose up -d
# 업데이트: docker compose pull && docker compose up -d
```

실행 후 브라우저에서 `http://<SERVER_IP>:5050`으로 접속하세요.  
소스 직접 빌드, GHCR 공개 설정, NAS 배포 팁은 [배포 가이드](docs/deployment.md)를 참고하세요.

---

## 상세 문서

| 문서 | 내용 |
| :--- | :--- |
| [docs/configuration.md](docs/configuration.md) | `config.json` 전체 옵션, 다중 카메라 오버라이드, `state.json`, 환경 변수 |
| [docs/deployment.md](docs/deployment.md) | Docker / NAS 배포, 비밀번호 해시, GitHub Actions GHCR 자동 빌드 |
| [docs/architecture.md](docs/architecture.md) | 시스템 아키텍처 다이어그램, 데이터 흐름, 디렉터리 및 파일별 역할 |
| [docs/api.md](docs/api.md) | HTTP API 전체 명세 및 외부 자동화(단축어/루틴) `curl` 예시 |

---

## 라이선스

[MIT License](LICENSE)
