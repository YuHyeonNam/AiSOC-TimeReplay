FROM golang:1.23.12-bookworm@sha256:167053a2bb901972bf2c1611f8f52c44d5fe7e762e5cab213708d82c421614db AS build
WORKDIR /src
ENV GOOS=windows GOARCH=amd64 CGO_ENABLED=0 GOTOOLCHAIN=local
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY *.go *.js *.html ./
RUN go test -mod=readonly -trimpath -buildvcs=false -c -o /out/TimeReplay.test.exe . \
    && go build -mod=readonly -trimpath -buildvcs=false -ldflags="-H=windowsgui" -o /out/TimeReplay.exe .

FROM scratch
COPY --from=build /out/ /
