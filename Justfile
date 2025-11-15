default:
    @just --list --justfile {{justfile()}}

tidy:
    go mod tidy

build:
    go build -o ./dist/ros-ipv6-gua-sync ./main.go

build-linux-amd64:
    GOOS=linux GOARCH=amd64 go build -o ./dist/ros-ipv6-gua-sync.linux-amd64 ./main.go

build-linux-arm64:
    GOOS=linux GOARCH=arm64 go build -o ./dist/ros-ipv6-gua-sync.linux-arm64 ./main.go

run *ARGS:
    go run ./main.go {{ARGS}}