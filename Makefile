# berth: build, test, cross-compile.
GO      ?= go
VERSION ?= 0.1.0-dev
LDFLAGS := -s -w -X github.com/Marble-rnd/berth/internal/cli.Version=$(VERSION)
PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64

.PHONY: build dist test e2e vet fmt image chart-lint chart-test check check-kind dev-tag dev-images toolbox-test dev-push dev-vendor wip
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
	$(GO) test -tags e2e ./e2e/ -v -timeout 45m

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

# ---- local-first development (no releases, x86 only): see docs/development.md
# make check       everything that needs no cluster: gofmt, vet, unit tests with -race, helm lint
# make check-kind  the cluster gates, on a fresh kind cluster made with hack/kind-node: BERTH_CONTEXT=kind-... make check-kind
# the dev tag is read once, when make starts, and handed to sub-makes: editing a file during a long run (check-kind) must not change which image a later step looks for
ifndef DEVTAG
DEVTAG := $(shell hack/devtag.sh)
endif
export DEVTAG

check:
	@test -z "$$(gofmt -l cmd internal e2e)" || { echo "gofmt needs to run on:"; gofmt -l cmd internal e2e; exit 1; }
	$(GO) vet ./... && $(GO) vet -tags e2e ./e2e/
	$(GO) test -race ./...
	$(MAKE) chart-lint
	@echo "check: ok"

# the e2e tests run ../bin/berth, so it is built first: a stale binary would test the old client against the new overlay
check-kind: build
	$(MAKE) chart-test BERTH_CONTEXT=$(BERTH_CONTEXT)
	$(MAKE) dev-images
	kind load docker-image berth-tools:$(DEVTAG) berth-toolbox:$(DEVTAG) --name $(patsubst kind-%,%,$(BERTH_CONTEXT))
	$(MAKE) toolbox-test
	TOOLS=berth-tools:$(DEVTAG) TOOLBOX=berth-toolbox:$(DEVTAG) overlay/test/run.sh $(BERTH_CONTEXT)
	BERTH_TOOLS=berth-tools:$(DEVTAG) BERTH_TOOLBOX=berth-toolbox:$(DEVTAG) BERTH_CONTEXT=$(BERTH_CONTEXT) $(GO) test -count=1 -tags e2e ./e2e/ -run 'TestImagesAndTiersInOverlayMode|TestToolsInOverlayMode|TestClipboardBridge|TestInitSteps|TestInitCtrlC|TestALeaseWithoutBash|TestTheLocalBinIsOnThePath|TestEditorsOnAPty|TestShellChoice|TestSyncFolders|TestClaudeInALease|TestSetupIsNotAShell|TestTransfersAreCompressed|TestParallelStreams|TestBerthignore|TestDeltaCopies|TestDeltaOfTheClaudePack|TestClaudeSessionsWithinTheCap|TestGitEngine|TestReadyLineAndQuotaMessage' -v -timeout 45m

dev-tag:
	@hack/devtag.sh

# x86 images tagged with the dev tag: berth (the provisioner), berth-tools (the overlay) and berth-toolbox (the tools)
dev-images:
	docker build --platform linux/amd64 -t berth/berth:$(DEVTAG) -t ghcr.io/marble-rnd/berth:$(DEVTAG) --build-arg VERSION=$(DEVTAG) .
	docker buildx build --platform linux/amd64 --load -t berth-tools:$(DEVTAG) -t ghcr.io/marble-rnd/berth-tools:$(DEVTAG) overlay
	docker buildx build --platform linux/amd64 --load -t berth-toolbox:$(DEVTAG) -t ghcr.io/marble-rnd/berth-toolbox:$(DEVTAG) toolbox

# every tool of the toolbox on stock Debian, Alpine and Ubuntu containers, without Kubernetes (needs docker and network): the dev image, or TOOLBOX=...
toolbox-test:
	toolbox/test/smoke.sh $(or $(TOOLBOX),berth-toolbox:$(DEVTAG))

# pushes them to the public packages as dev-* tags (needs: gh auth token | docker login ghcr.io -u <user> --password-stdin).
# Old dev-* versions are cleaned up by hand later, from the package settings or the packages API.
dev-push: dev-images
	docker push ghcr.io/marble-rnd/berth:$(DEVTAG)
	docker push ghcr.io/marble-rnd/berth-tools:$(DEVTAG)
	docker push ghcr.io/marble-rnd/berth-toolbox:$(DEVTAG)

# the chart into a kubeman worktree: make dev-vendor KUBEMAN=../kubeman-workers
dev-vendor:
	hack/vendor-to-kubeman.sh $(KUBEMAN)

# backup without CI: the wip branch triggers no workflow (they run on main, tags and pull requests)
wip:
	git push origin HEAD:refs/heads/wip --force-with-lease
