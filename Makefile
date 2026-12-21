# berth: build, test, cross-compile.
GO      ?= go
VERSION ?= 0.1.0-dev
LDFLAGS := -s -w -X github.com/Marble-rnd/berth/internal/cli.Version=$(VERSION)
PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64

.PHONY: build dist test e2e vet fmt image chart-lint chart-test
build:
	$(GO) build -o bin/berth ./cmd/berth

# static binaries for every platform in dist/
dist:
	@for p in $(PLATFORMS); do os=$${p%/*}; arch=$${p#*/}; \
	  CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o dist/berth-$$os-$$arch ./cmd/berth && echo dist/berth-$$os-$$arch; done

test:
	$(GO) test ./...

# needs a kind cluster running the berth contract: BERTH_CONTEXT=kind-... make e2e
e2e: build
	$(GO) test -tags e2e ./e2e/ -v -timeout 25m

vet:
	$(GO) vet ./... && $(GO) vet -tags e2e ./e2e/

fmt:
	gofmt -w cmd internal e2e

# the provisioner image (berth provisioner); a release publishes it to ghcr.io/marble-rnd/berth, see docs/releasing.md
image:
	docker build -t berth/berth:dev --build-arg VERSION=$(VERSION) .

chart-lint:
	helm lint charts/berth -f charts/berth/ci/test-values.yaml

# installs the chart on a kind cluster and checks RBAC and admission: BERTH_CONTEXT=kind-... make chart-test
chart-test: build
	$(MAKE) image
	kind load docker-image berth/berth:dev --name $(patsubst kind-%,%,$(BERTH_CONTEXT))
	hack/test-chart.sh $(BERTH_CONTEXT)
