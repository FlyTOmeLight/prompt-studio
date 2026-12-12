export GOWORK := off

.PHONY: build test fmt doc check
build:
	go build -o bin/prompt-studio ./cmd/server

test:
	go test ./...
	cd pkg/promptspec && go test ./...

fmt:
	gorgeous ./...

doc:
	bash scripts/generate-openapi.sh

check:
	gorgeous -d ./...
	bash scripts/generate-openapi.sh --check
