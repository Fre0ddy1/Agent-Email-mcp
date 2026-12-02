.PHONY: build web test check demo clean

build: web
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o mailmcp ./cmd/mailmcp

web:
	npm --prefix web ci
	npm --prefix web run build

test:
	go test ./... -count=1

check:
	./scripts/check.sh

demo:
	go run ./cmd/mailmcp demo

clean:
	rm -f mailmcp mailmcp.exe
	rm -rf .demo-data
