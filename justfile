default:
    @just --list

install:
    npm --prefix web install

dev-backend:
    go run ./cmd/server

dev-frontend:
    npm --prefix web run dev

build-frontend:
    npm --prefix web run build

build-backend version="dev":
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version={{version}}" -o bin/gitlab-ci-analyzer ./cmd/server

build version="dev": build-frontend
    just build-backend {{version}}

test:
    CGO_ENABLED=0 go test -v ./... && npm --prefix web run typecheck

test-integration:
    CGO_ENABLED=0 go test -tags=integration -v ./tests/integration/...

check-spec-drift fixtures="testdata/fixtures/gitlab-19-sample.json":
    CGO_ENABLED=0 go run ./cmd/specdrift -spec testdata/gitlab-openapi.yaml -fixtures {{fixtures}}

mock-gitlab port="4010":
    npx --yes @stoplight/prism-cli mock -h 127.0.0.1 -p {{port}} testdata/gitlab-openapi.yaml

dev-mock port="4010":
    GITLAB_URL=http://127.0.0.1:{{port}} GITLAB_TOKEN=glpat-prism-mock DATA_DIR=./data go run ./cmd/server

lint:
    golangci-lint run ./...

docker-build tag="gitlab-ci-analyzer:dev":
    docker build -t {{tag}} .

docker-build-multiarch tag="gitlab-ci-analyzer:dev":
    docker buildx build --platform linux/amd64,linux/arm64 -t {{tag}} .
