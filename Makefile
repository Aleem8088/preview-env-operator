# Image used by docker-build, kind-load and the e2e test.
IMG ?= preview-env-operator:dev
KIND_CLUSTER ?= preview-env-e2e

# Tool versions. Bumped by hand (or by Dependabot for the go.mod side).
CONTROLLER_TOOLS_VERSION ?= v0.23.0
GOLANGCI_LINT_VERSION ?= v2.16.0
ENVTEST_VERSION ?= release-0.25
ENVTEST_K8S_VERSION ?= 1.37.0

LOCALBIN ?= $(shell pwd)/bin
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
GOLANGCI_LINT ?= $(LOCALBIN)/golangci-lint
SETUP_ENVTEST ?= $(LOCALBIN)/setup-envtest

SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec

.PHONY: all
all: build

##@ General

.PHONY: help
help: ## Show this help.
	@awk 'BEGIN {FS = ":.*##"; printf "Usage: make <target>\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  %-18s %s\n", $$1, $$2 } /^##@/ { printf "\n%s\n", substr($$0, 5) }' $(MAKEFILE_LIST)

##@ Development

.PHONY: manifests
manifests: controller-gen ## Generate the CRD and the manager ClusterRole from code markers.
	$(CONTROLLER_GEN) rbac:roleName=preview-env-manager crd paths="./..." \
		output:crd:artifacts:config=config/crd/bases output:rbac:artifacts:config=config/rbac

.PHONY: generate
generate: controller-gen ## Generate DeepCopy methods.
	$(CONTROLLER_GEN) object paths="./api/..."

.PHONY: verify-generated
verify-generated: manifests generate ## Fail if generated files are out of date.
	@git diff --exit-code -- config/ api/ || (echo "generated files are stale: run 'make manifests generate'" && exit 1)

.PHONY: fmt
fmt: ## Run go fmt.
	go fmt ./...

.PHONY: vet
vet: ## Run go vet.
	go vet ./...

.PHONY: lint
lint: golangci-lint ## Run golangci-lint.
	$(GOLANGCI_LINT) run

.PHONY: test
test: manifests generate setup-envtest ## Run unit and envtest controller tests.
	KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)" \
		go test ./... -race -coverprofile cover.out -covermode atomic
	go tool cover -func cover.out | tail -n 1

.PHONY: test-unit
test-unit: ## Run only the tests that need no API server.
	go test ./internal/resources/... ./internal/config/... ./internal/metrics/... -race

##@ Build

.PHONY: build
build: generate ## Build the manager binary.
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/manager ./cmd

.PHONY: docker-build
docker-build: ## Build the operator image.
	docker build -t $(IMG) .

.PHONY: kustomize-build
kustomize-build: ## Render the default install manifests.
	kubectl kustomize config/default

##@ End-to-end

.PHONY: kind-create
kind-create: ## Create the kind cluster used by the e2e test.
	kind create cluster --name $(KIND_CLUSTER) --wait 120s

.PHONY: kind-load
kind-load: ## Load the operator image into kind.
	kind load docker-image $(IMG) --name $(KIND_CLUSTER)

.PHONY: deploy
deploy: ## Install the CRD, RBAC, policy and manager into the current kube context.
	kubectl apply -k config/default
	kubectl -n preview-env-system rollout status deploy/preview-env-controller-manager --timeout=120s

.PHONY: undeploy
undeploy: ## Remove everything installed by deploy.
	kubectl delete -k config/default --ignore-not-found

.PHONY: e2e
e2e: ## Run the e2e script against the current kube context (expects deploy to have run).
	./hack/e2e.sh

.PHONY: kind-e2e
kind-e2e: docker-build kind-create kind-load deploy e2e ## Full local e2e: build, kind, deploy, test.

.PHONY: kind-delete
kind-delete: ## Delete the e2e kind cluster.
	kind delete cluster --name $(KIND_CLUSTER)

##@ Tools

$(LOCALBIN):
	mkdir -p $(LOCALBIN)

.PHONY: controller-gen
controller-gen: $(LOCALBIN)
	@test -x $(CONTROLLER_GEN) && $(CONTROLLER_GEN) --version | grep -q $(CONTROLLER_TOOLS_VERSION) || \
		GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_TOOLS_VERSION)

.PHONY: golangci-lint
golangci-lint: $(LOCALBIN)
	@test -x $(GOLANGCI_LINT) && $(GOLANGCI_LINT) version --short | grep -q $(GOLANGCI_LINT_VERSION:v%=%) || \
		GOBIN=$(LOCALBIN) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

.PHONY: setup-envtest
setup-envtest: $(LOCALBIN)
	@test -x $(SETUP_ENVTEST) || GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-runtime/tools/setup-envtest@$(ENVTEST_VERSION)
