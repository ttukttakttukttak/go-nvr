# 설치 및 배포 가이드

## 1. 준비 사항

1. Docker 및 Docker Compose 설치
2. [`config/config.example.json`](../config/config.example.json)을 `config/config.json`으로 복사
3. 카메라 IP/계정, 디스코드 웹훅(선택) 수정 — 상세 옵션은 [설정 가이드](configuration.md) 참고

---

## 2. 로컬/NAS 직접 빌드 & 실행

### 비밀번호 해시 생성 (권장)
평문 비밀번호 대신 PBKDF2-HMAC-SHA256 해시를 `config/config.json`의 `auth.password`에 넣으려면 아래 명령을 실행하세요.

```bash
docker compose run --rm go-nvr -hash-password "원하는_비밀번호"
```

출력된 `pbkdf2$210000$...` 문자열을 `config/config.json`의 `auth.password`에 붙여넣습니다.

### 빌드 및 실행
`docker-compose.yaml`의 볼륨 경로(`./config`, `./recordings`)를 필요에 따라 NAS 실제 경로(예: `/volume1/docker/go-nvr/config`, `/volume1/video/CCTV`)로 바꾼 뒤 실행하세요.

```bash
docker compose up -d --build
```

실행 후 브라우저에서 `http://<SERVER_IP>:5050`으로 접속합니다.

---

## 3. GitHub Actions 자동 이미지 빌드 (GHCR)

저장소의 [`.github/workflows/docker-publish.yml`](../.github/workflows/docker-publish.yml) 워크플로는 `main`/`master` 푸시, `v*` 태그, 수동 실행(`workflow_dispatch`) 시 자동으로 아래 작업을 수행합니다.

1. `go vet ./...` 및 `go test -race -v ./...` 실행
2. `linux/amd64`, `linux/arm64` 멀티 아키텍처 Docker 이미지 빌드 (`alpine:3.25` 기반)
3. GitHub Container Registry(`ghcr.io/<GITHUB_USER>/<REPO_NAME>`)에 자동 푸시

### 패키지 공개 설정 및 pull
- 처음 푸시된 GHCR 패키지는 기본적으로 비공개(Private)일 수 있습니다.
- GitHub 저장소 **Packages → 패키지 설정 → Change visibility(Public)** 로 변경하거나, 서버에서 `docker login ghcr.io`로 로그인한 뒤 이미지를 받아 쓰세요.

### GHCR 이미지용 `docker-compose.yaml` 예시
```yaml
services:
  go-nvr:
    container_name: go-nvr
    image: ghcr.io/<GITHUB_USER>/<REPO_NAME>:latest
    restart: unless-stopped
    mem_limit: 192m
    environment:
      - TZ=Asia/Seoul
    volumes:
      - /etc/localtime:/etc/localtime:ro
      - ./config:/config
      - ./recordings:/recordings
    ports:
      - "5050:5000"
```

---

## 4. 운영 팁

- **다중 카메라 메모리 제한**: 카메라 1~2대는 `mem_limit: 192m`으로 충분하지만, **3대 이상 동시 연결 시** FFmpeg 버퍼 여유를 위해 `mem_limit`을 `256m`~`384m` 정도로 올리는 것을 권장합니다.
- **민감 정보 보호**: `.gitignore`에 `config/config.json` 및 `config/state.json`이 제외되어 있습니다. 커밋 전 `git status`로 민감 파일이 포함되지 않았는지 확인하세요.
- **불필요한 이미지/빌드 캐시 정리**:
  ```bash
  docker image prune -f && docker builder prune -f
  ```
