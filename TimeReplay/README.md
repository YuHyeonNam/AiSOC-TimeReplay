# Time Replay

Windows x64 데스크톱 앱의 Go 소스다. 화면은 `index.html`, 데스크톱 브리지는
`desktop_bridge.js`, 재생 및 AiSOC 전송은 `play.go`에서 수정한다.

저장소 루트에서 `Deploy-Windows.ps1`을 실행하면 이 폴더의 Dockerfile로
`TimeReplay.exe`를 빌드하고 테스트한다. 이후 실행 파일을 Windows 배포 TAR의
`TimeReplay/`에 시나리오와 함께 넣는다. 시나리오는 체크섬이 고정된 공통 배포 입력에서 가져온다.

설치 환경과 공통 배포 방법은 [Windows 배포 가이드](../windows-release/README.md)를 참고한다.
