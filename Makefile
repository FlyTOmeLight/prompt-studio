export GOWORK := off

.PHONY: web build test integration fmt doc check docker

build:
	go build -tags=nomsgpack -o bin/prompt-studio ./cmd/server

test:
	go test -tags=nomsgpack ./cmd/... ./internal/... ./service/... ./sdk/...
	cd pkg/promptspec && go test ./...

integration:
	@test -n "$$TEST_DATABASE_URL" || (echo 'TEST_DATABASE_URL is required'; exit 1)
	go test -tags=nomsgpack -race -count=1 ./cmd/... ./internal/... ./service/... ./sdk/...
	cd pkg/promptspec && go test -race -count=1 ./...
	go vet -tags=nomsgpack ./...
	cd pkg/promptspec && go vet ./...

fmt:
	gorgeous .
	cd pkg/promptspec && gorgeous .

doc:
	bash scripts/generate-openapi.sh

check:
	gorgeous -d .
	cd pkg/promptspec && gorgeous -d .
	bash scripts/generate-openapi.sh --check
	go mod tidy -diff
	cd pkg/promptspec && go mod tidy -diff

docker:
	docker build -t prompt-studio:local .

web:
	cd web && npm ci && npm run format:check && npm run build
