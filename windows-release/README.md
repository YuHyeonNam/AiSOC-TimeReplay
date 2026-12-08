# AiSOC v22.2.0 Windows 배포

원본 파일은 AiSOC `v22.2.0` 커밋 `6d0a49702d03e01382f0be962fb37fc91399cfcf`에서 가져왔다. 배포는 원본과 파일 트리가 동일한 이 저장소의 기준 커밋 `c20e5510a179f6b64359279220838db23f59a41f`을 기준으로 한다.
원본 소스 폴더는 유지하고, 변경은 `windows-release/patches`에 Git diff로 보관한다.

| 패치 | 내용 |
|---|---|
| 01 | Explore의 생성 쿼리 재실행 및 화면 테스트 |
| 02 | 자연어 검색 조건, 이벤트 저장소 쿼리 및 API 테스트 |
| 03 | Hunt 화면, 검색 API 연결 및 테스트 |
| 04 | Copilot의 경보 기록 조회 |
| 05 | 기존 개발 환경의 탐지·수집 Compose 오버레이 |
| 06 | Agents의 Hunt 조회 및 백엔드 연결 |
| 07 | 재생 로그의 Syslog·LEEF 증적 매핑 |
| 08 | 재생된 Wazuh의 cron·PHP 정리 감사 기록 자동 경보 제외 |

## 실행

Windows PowerShell, Git, Python 3.12 이상, Docker Desktop Linux 엔진이 필요하다.
Web 이미지는 upstream Dockerfile로 다시 빌드하며 패키지 레지스트리 접근이 필요할 수 있다.

```powershell
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\Deploy-Windows.ps1 -CheckOnly
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\Deploy-Windows.ps1 -OutputDirectory 'D:\release-output'
```

기본 실행은 `inputs.json`에 고정된 공개 GitHub Release의 입력 파일을 내려받는다.
각 조각과 합친 TAR의 SHA-256을 확인하고, 다음 빌드에 재사용하도록 출력 폴더의 `inputs/`에 보관한다.
이미 검증된 로컬 입력을 쓰려면 `-BasePackage`에 TAR를 지정하고 옆에 `.tar.sha256`을 둔다.
입력 TAR는 Ollama, 모델, 시나리오, WebView2 설치 파일과 재빌드 대상 이외의 이미지·탐지 콘텐츠를 제공한다.

## 코드 수정 위치

- AiSOC 변경은 `windows-release/patches/`에 원본 기준 Git 패치로 추가한다.
- Time Replay는 루트의 `TimeReplay/`에서 직접 수정한다. 배포 때 현재 소스로 Windows x64 실행 파일을 새로 빌드한다.
- 시작·재시작·초기화·GPU 설정 PowerShell과 Windows Compose 오버레이는 `windows-release/package/`에서 수정한다.
  이 폴더 구조가 최종 TAR에 반영된다.
- 05번 패치는 개발용 바인드 마운트 설정이다. 배포에서는 `package/`의 이미지 기반 Compose 오버레이를 사용한다.

배포 스크립트는 작업 폴더에서 패치를 적용하고 API·Agents·Ingest·Fusion·Web 이미지를 빌드한다.
Time Replay는 버전이 고정된 Go 컨테이너에서 빌드하고, Windows 테스트와 시나리오 파싱을 실행한다.
이후 Compose 태그, 이미지 목록과 SHA-256을 갱신하고, 최초 및 반복 설치 구성 검증을 거쳐 최종 TAR를 생성한다.
실행 로그와 실패 시 진단에 사용할 작업 폴더는 출력 폴더의 `aisoc-stage-*`에 남는다.
출력 디렉터리에는 기존 최종 TAR와 겹치지 않는 경로를 사용한다.

`-CheckOnly`는 패치 적용 가능 여부를 검사한다. 배포 스크립트의 구성 검증은 전체 서비스 기동과
실제 입력·검색·GPU 추론을 통한 종단 간 검증을 대체하지 않는다.
