.PHONY: generate test build docker

GO_IMAGE := golang:1.24-alpine

generate:
	docker run --rm -v "$(PWD):/src" -w /src $(GO_IMAGE) \
		sh -c 'go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.4.1 -config openapi/oapi-codegen.yaml openapi/openapi.yaml'

test:
	docker run --rm -v "$(PWD):/src" -w /src $(GO_IMAGE) \
		sh -c 'go vet ./... && go test -race -v ./...'

build:
	docker run --rm -v "$(PWD):/src" -w /src $(GO_IMAGE) \
		sh -c 'CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o dist/carvera-bridge ./cmd/carvera-bridge'

docker:
	docker build -t carvera-bridge:local .
