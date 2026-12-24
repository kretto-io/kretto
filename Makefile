# Action Controller - Build Commands for Linux
# Usage: make <target>

# Paths
API_PATH := ./api/actions/v1alpha1
CRD_OUTPUT := ./config/crd
WEBHOOK_OUTPUT := ./config/webhook
WEBHOOK_CODE_PATH := ./internal/webhook/v1alpha1
CHART_PATH := ./charts/kretto
CHART_CRD_PATH := $(CHART_PATH)/charts/crds/crds
ACTION_CHART_PATH := ./charts/kretto-action

# UI (frontend)
UI_DIR := ./web/static
UI_DIST := $(UI_DIR)/dist
UI_SRC := $(UI_DIR)/index.html \
          $(UI_DIR)/package.json \
          $(UI_DIR)/package-lock.json \
          $(UI_DIR)/tsconfig.json \
          $(UI_DIR)/vite.config.ts \
          $(shell find $(UI_DIR)/src -type f 2>/dev/null)

# GOPATH
GOPATH := $(shell go env GOPATH)
export PATH := $(GOPATH)/bin:$(PATH)

# Colors (using printf-compatible octal escapes)
C := \033
CYAN := $(C)[0;36m
GREEN := $(C)[0;32m
YELLOW := $(C)[0;33m
RED := $(C)[0;31m
GRAY := $(C)[0;90m
WHITE := $(C)[0;37m
NC := $(C)[0m

# go test flags:
#   make test V=1                       → adds -v (verbose)
#   make test GO_TEST_FLAGS="-v -race"  → custom flags (take precedence over V)
V ?=
GO_TEST_FLAGS ?= $(if $(V),-v,)

.PHONY: help generate manifests webhooks check-webhooks view-webhooks generate-all install run build-krettoctl tidy build-ui test test-go test-ui build docker-build test-integration chart-check chart-unittest chart-crds openapi openapi-check clean

help: ## Show this help
	@printf "\n"
	@printf "$(CYAN)Action Controller - Build Commands$(NC)\n"
	@printf "$(CYAN)==================================$(NC)\n\n"
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  $(GREEN)%-18s$(NC) - %s\n", $$1, $$2}'
	@printf "\n$(CYAN)Examples:$(NC)\n"
	@printf "  make generate-all    - Generate everything\n"
	@printf "  make webhooks        - Generate only webhooks\n"
	@printf "  make install         - Deploy to cluster\n"
	@printf "  make view-webhooks   - View generated webhook YAML\n"
	@printf "\n$(CYAN)Options:$(NC)\n"
	@printf "  $(GREEN)V=1$(NC)                - verbose go test (-v), e.g. make test V=1\n"
	@printf "  $(GREEN)GO_TEST_FLAGS=...$(NC)   - extra go test flags, e.g. make test GO_TEST_FLAGS=\"-v -race\"\n"
	@printf "\n$(CYAN)Paths:$(NC)\n"
	@printf "  API types:    $(API_PATH)\n"
	@printf "  Webhooks:     $(WEBHOOK_CODE_PATH)\n"
	@printf "  CRD output:   $(CRD_OUTPUT)\n"
	@printf "  Webhook output: $(WEBHOOK_OUTPUT)\n\n"

# controller-gen version used to generate deepcopy and CRDs. It must match the version recorded in
# config/crd/*.yaml (controller-gen.kubebuilder.io/version): a different generator rewrites the CRD
# schema silently, so "latest" is not acceptable here.
CONTROLLER_GEN_VERSION := v0.21.0

.PHONY: ensure-controller-gen
ensure-controller-gen:
	@if ! command -v controller-gen >/dev/null 2>&1 || [ "$$(controller-gen --version 2>/dev/null | awk '{print $$2}')" != "$(CONTROLLER_GEN_VERSION)" ]; then \
		printf "$(YELLOW)Installing controller-gen $(CONTROLLER_GEN_VERSION)...$(NC)\n"; \
		go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_GEN_VERSION); \
	fi

generate: ensure-controller-gen ## Generate deepcopy and CRD manifests
	@printf "\n$(CYAN)=== Generating deepcopy and CRD manifests ===$(NC)\n"
	@if [ ! -d "$(API_PATH)" ]; then \
		printf "$(RED)ERROR: API path not found: $(API_PATH)$(NC)\n"; \
		printf "$(YELLOW)Creating directory structure...$(NC)\n"; \
		mkdir -p $(API_PATH) $(CRD_OUTPUT); \
		printf "$(YELLOW)Please add your types to $(API_PATH)/action_types.go$(NC)\n"; \
		exit 1; \
	fi
	@printf "$(CYAN)Generating deepcopy for: $(API_PATH)$(NC)\n"
	controller-gen object paths="$(API_PATH)"
	@printf "$(CYAN)Generating CRD manifests in: $(CRD_OUTPUT)$(NC)\n"
	controller-gen crd paths="$(API_PATH)" output:crd:artifacts:config="$(CRD_OUTPUT)"
	@printf "$(GREEN)✓ Generation complete!$(NC)\n"
	@for f in $(CRD_OUTPUT)/*.yaml; do \
		[ -f "$$f" ] && printf "  $(GRAY)Generated: %s$(NC)\n" "$$(basename $$f)"; \
	done
	@$(MAKE) --no-print-directory chart-crds

manifests: ensure-controller-gen ## Generate CRD manifests only
	@printf "\n$(CYAN)=== Generating CRD manifests ===$(NC)\n"
	@mkdir -p $(CRD_OUTPUT)
	@printf "$(CYAN)Processing API dir: $(API_PATH)$(NC)\n"
	controller-gen crd paths="$(API_PATH)" output:crd:artifacts:config="$(CRD_OUTPUT)"
	@printf "$(GREEN)✓ CRD manifests generated$(NC)\n"
	@for f in $(CRD_OUTPUT)/*.yaml; do \
		[ -f "$$f" ] && printf "  $(GRAY)Created: %s$(NC)\n" "$$(basename $$f)"; \
	done
	@$(MAKE) --no-print-directory chart-crds

webhooks: ensure-controller-gen ## Generate webhook manifests from code
	@printf "\n$(CYAN)=== Generating Webhook manifests and code ===$(NC)\n"
	@if [ ! -d "$(WEBHOOK_CODE_PATH)" ]; then \
		printf "$(RED)ERROR: Webhook code path not found: $(WEBHOOK_CODE_PATH)$(NC)\n"; \
		exit 1; \
	fi
	@printf "$(CYAN)Found webhook files:$(NC)\n"
	@for f in $(WEBHOOK_CODE_PATH)/*.go; do \
		[ -f "$$f" ] || continue; \
		marker=""; \
		case "$$f" in *_test.go) marker=" (test)" ;; esac; \
		printf "  📝 %s%s\n" "$$(basename $$f)" "$$marker"; \
	done
	@printf "\n$(CYAN)Checking webhook markers:$(NC)\n"
	@has_markers=0; \
	for f in $(WEBHOOK_CODE_PATH)/*.go; do \
		[ -f "$$f" ] || continue; \
		case "$$f" in *_test.go) continue ;; esac; \
		if grep -q '+kubebuilder:webhook' "$$f" 2>/dev/null; then \
			has_markers=1; \
			printf "  $(GREEN)✓ Found in %s:$(NC)\n" "$$(basename $$f)"; \
			grep '+kubebuilder:webhook' "$$f" | while read -r line; do \
				printf "    $(GRAY)%s$(NC)\n" "$$line"; \
			done; \
		fi; \
	done; \
	if [ $$has_markers -eq 0 ]; then \
		printf "  $(YELLOW)⚠ No +kubebuilder:webhook markers found!$(NC)\n"; \
		printf "  $(YELLOW)Webhook manifests will still be generated if handlers exist$(NC)\n"; \
	fi
	@mkdir -p $(WEBHOOK_OUTPUT)
	@printf "\n$(CYAN)Generating webhook manifests from: $(WEBHOOK_CODE_PATH)$(NC)\n"
	@printf "$(GRAY)Output directory: $(WEBHOOK_OUTPUT)$(NC)\n"
	controller-gen webhook paths="$(WEBHOOK_CODE_PATH)" output:webhook:artifacts:config="$(WEBHOOK_OUTPUT)"
	@printf "$(GREEN)✓ Webhook generation complete!$(NC)\n"
	@printf "\n$(CYAN)Generated webhook manifests:$(NC)\n"
	@for f in $(WEBHOOK_OUTPUT)/*.yaml; do \
		[ -f "$$f" ] || continue; \
		size_kb=$$(du -k "$$f" | cut -f1); \
		printf "  $(GREEN)📄 %s (%s KB)$(NC)\n" "$$(basename $$f)" "$$size_kb"; \
		mutating=$$(grep -c "kind: MutatingWebhookConfiguration" "$$f" 2>/dev/null || true); \
		validating=$$(grep -c "kind: ValidatingWebhookConfiguration" "$$f" 2>/dev/null || true); \
		[ $$mutating -gt 0 ] && printf "    $(CYAN)- %s MutatingWebhookConfiguration$(NC)\n" "$$mutating"; \
		[ $$validating -gt 0 ] && printf "    $(CYAN)- %s ValidatingWebhookConfiguration$(NC)\n" "$$validating"; \
		[ $$mutating -eq 0 ] && [ $$validating -eq 0 ] && printf "    $(YELLOW)- Other resources$(NC)\n"; \
	done
	@printf "\n$(CYAN)=== Next Steps ===$(NC)\n"
	@printf "$(WHITE)  1. Generated manifests are in: $(WEBHOOK_OUTPUT)$(NC)\n"
	@printf "$(WHITE)  2. Review generated manifests before deployment$(NC)\n"
	@printf "$(WHITE)  3. Deploy webhooks: make install$(NC)\n"
	@printf "$(WHITE)  4. For Helm: copy manifests to chart templates and add cert-manager support$(NC)\n\n"

check-webhooks: ## Check webhook markers in source files
	@printf "\n$(CYAN)=== Checking webhook markers ===$(NC)\n"
	@if [ ! -d "$(WEBHOOK_CODE_PATH)" ]; then \
		printf "$(RED)ERROR: Webhook path not found: $(WEBHOOK_CODE_PATH)$(NC)\n"; \
		exit 1; \
	fi
	@printf "$(CYAN)Searching for webhook markers in $(WEBHOOK_CODE_PATH)$(NC)\n"
	@for f in $(WEBHOOK_CODE_PATH)/*.go; do \
		[ -f "$$f" ] || continue; \
		printf "\n  $(WHITE)File: %s$(NC)\n" "$$(basename $$f)"; \
		if grep -q '+kubebuilder:webhook' "$$f" 2>/dev/null; then \
			grep '+kubebuilder:webhook' "$$f" | while read -r line; do \
				printf "    $(GREEN)✓ %s$(NC)\n" "$$(echo "$$line" | xargs)"; \
			done; \
		else \
			printf "    $(RED)✗ No webhook markers found$(NC)\n"; \
		fi; \
		if grep -qE 'func\s*\(.*\)\s*(Default|ValidateCreate|ValidateUpdate|ValidateDelete)' "$$f" 2>/dev/null; then \
			printf "    $(GREEN)✓ Webhook handler methods found$(NC)\n"; \
		fi; \
	done
	@printf "\n"

view-webhooks: ## View generated webhook manifests
	@printf "\n$(CYAN)=== Viewing Webhook Manifests ===$(NC)\n"
	@manifests_file="$(WEBHOOK_OUTPUT)/manifests.yaml"; \
	if [ -f "$$manifests_file" ]; then \
		printf "$(CYAN)Full content of manifests.yaml:$(NC)\n"; \
		printf "$(GRAY)============================================================$(NC)\n"; \
		while IFS= read -r line; do \
			case "$$line" in \
				apiVersion:*|kind:*|metadata:*|spec:*) \
					printf "$(YELLOW)%s$(NC)\n" "$$line" ;; \
				name:*webhook*) \
					printf "$(GREEN)%s$(NC)\n" "$$line" ;; \
				service:*|namespace:*|path:*|failurePolicy:*) \
					printf "$(CYAN)%s$(NC)\n" "$$line" ;; \
				*) \
					printf "$(GRAY)%s$(NC)\n" "$$line" ;; \
			esac; \
		done < "$$manifests_file"; \
		printf "$(GRAY)============================================================$(NC)\n"; \
	else \
		printf "$(RED)manifests.yaml not found in $(WEBHOOK_OUTPUT)$(NC)\n"; \
		printf "$(YELLOW)Run 'make webhooks' first$(NC)\n"; \
	fi

generate-all: generate manifests webhooks ## Full generation (deepcopy + CRD + webhooks)
	@printf "\n$(CYAN)Current project structure:$(NC)\n"
	@printf "  $(GRAY)API types: $(API_PATH)$(NC)\n"
	@printf "  $(GRAY)Webhooks: $(WEBHOOK_CODE_PATH)$(NC)\n\n"
	@printf "$(GREEN)✓ All generation complete!$(NC)\n"

install: ## Install CRD and webhooks to cluster
	@printf "\n$(CYAN)=== Installing CRD ===$(NC)\n"
	@crd_file="$(CRD_OUTPUT)/kretto.io_actions.yaml"; \
	if [ -f "$$crd_file" ]; then \
		kubectl apply -f "$$crd_file"; \
		printf "$(GREEN)✓ CRD installed$(NC)\n"; \
	else \
		printf "$(YELLOW)CRD file not found. Listing available:$(NC)\n"; \
		ls $(CRD_OUTPUT)/*.yaml 2>/dev/null | while read -r f; do \
			printf "  %s\n" "$$(basename $$f)"; \
		done; \
	fi
	@printf "\n$(CYAN)=== Installing Webhooks ===$(NC)\n"
	@if [ -d "$(WEBHOOK_OUTPUT)" ] && ls $(WEBHOOK_OUTPUT)/*.yaml >/dev/null 2>&1; then \
		printf "$(CYAN)Applying webhook manifests...$(NC)\n"; \
		kubectl apply -f $(WEBHOOK_OUTPUT); \
		printf "$(GREEN)✓ Webhooks installed$(NC)\n"; \
		printf "$(YELLOW)⚠ Remember to ensure cert-manager is running or certificates are manually configured$(NC)\n"; \
	else \
		printf "$(YELLOW)No webhook manifests found in $(WEBHOOK_OUTPUT)$(NC)\n"; \
		printf "$(YELLOW)Run 'make generate-all' first$(NC)\n"; \
	fi

run: ## Run controller locally (webhooks enabled)
	@printf "\n$(CYAN)=== Starting controller ===$(NC)\n"
	@printf "$(YELLOW)Webhooks are ENABLED by default for full functionality testing$(NC)\n"
	@printf "$(GRAY)For local development without TLS, use: ENABLE_WEBHOOKS=false$(NC)\n"
	ENABLE_WEBHOOKS=true WEB_AUTH_ALLOW_ANONYMOUS=true go run -tags dev ./main.go

# Service version metadata: injected via -ldflags into the binary and passed as build args to the
# container image. Without an explicit VERSION it falls back to git describe (tag or tag-N-gsha).
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo unset)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unset)
BUILD_TIME ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
BUILD_TAGS ?=
IMAGE ?= kretto:$(VERSION)

VERSION_LDFLAGS := -X github.com/kretto-io/kretto/version.Release=$(VERSION) \
	-X github.com/kretto-io/kretto/version.Commit=$(COMMIT) \
	-X github.com/kretto-io/kretto/version.BuildTime=$(BUILD_TIME)

# krettoctl version metadata (injected via -ldflags)
KRETTOCTL_VERSION ?= dev
KRETTOCTL_COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
KRETTOCTL_BUILD_TIME ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

KRETTOCTL_LDFLAGS := -X github.com/kretto-io/kretto/version.Release=$(KRETTOCTL_VERSION) \
	-X github.com/kretto-io/kretto/version.Commit=$(KRETTOCTL_COMMIT) \
	-X github.com/kretto-io/kretto/version.BuildTime=$(KRETTOCTL_BUILD_TIME)

build-krettoctl: ## Build the krettoctl CLI
	@printf "\n$(CYAN)=== Building krettoctl ===$(NC)\n"
	go build -ldflags "$(KRETTOCTL_LDFLAGS)" -o krettoctl ./cmd/krettoctl/
	@printf "$(GREEN)✓ krettoctl built (./krettoctl)$(NC)\n"

tidy: ## Tidy Go modules (go mod tidy)
	@printf "\n$(CYAN)=== Tidying Go modules ===$(NC)\n"
	go mod tidy
	@printf "$(GREEN)✓ go mod tidy complete$(NC)\n"

build-ui: $(UI_DIST) ## Build React UI (only when sources changed)

$(UI_DIST): $(UI_SRC)
	@printf "\n$(CYAN)=== Building React UI ===$(NC)\n"
	cd $(UI_DIR) && npm ci --ignore-scripts 2>/dev/null || npm install --ignore-scripts
	cd $(UI_DIR) && npm run build
	@printf "$(GREEN)✓ UI built$(NC)\n"

test: build-ui test-ui test-go ## Run all tests (UI build + UI tests + Go tests; V=1 for -v)
	@printf "$(GREEN)✓ All tests complete$(NC)\n"

test-go: ## Run only Go tests (V=1 for -v)
	@printf "\n$(CYAN)=== Running Go tests ===$(NC)\n"
	go test $(GO_TEST_FLAGS) ./... -coverprofile=coverage.out

test-ui: build-ui ## Run only frontend (UI) tests
	@printf "\n$(CYAN)=== Running frontend tests ===$(NC)\n"
	cd web/static && npm run test


openapi: ## Generate the OpenAPI specification of the HTTP API (api/openapi/openapi.yaml)
	@printf "\n$(CYAN)=== Generating OpenAPI specification ===$(NC)\n"
	go run ./tools/openapi -out api/openapi/openapi.yaml
	@printf "$(GREEN)✓ OpenAPI specification generated$(NC)\n"

openapi-check: ## Verify that api/openapi/openapi.yaml matches the HTTP API code
	@printf "\n$(CYAN)=== Checking OpenAPI specification ===$(NC)\n"
	go run ./tools/openapi -check -out api/openapi/openapi.yaml
	@printf "$(GREEN)✓ OpenAPI specification is up to date$(NC)\n"

build: build-ui ## Build the application (includes UI)
	@printf "\n$(CYAN)=== Building application ===$(NC)\n"
	go build -ldflags "$(VERSION_LDFLAGS)" .
	@printf "$(GREEN)✓ Build complete ($(VERSION))$(NC)\n"

docker-build: ## Build the container image with version metadata passed as build args
	@printf "\n$(CYAN)=== Building container image ===$(NC)\n"
	docker build \
		--build-arg CI_COMMIT_TAG=$(VERSION) \
		--build-arg GIT_COMMIT=$(COMMIT) \
		--build-arg BUILD_TIME=$(BUILD_TIME) \
		--build-arg BUILD_TAGS=$(BUILD_TAGS) \
		-t $(IMAGE) .
	@printf "$(GREEN)✓ Image built: $(IMAGE)$(NC)\n"

# test-integration — all tests tagged `integration` in ./redis/... (Docker required).
# No `-run Integration`: selection is by build tag, while a name filter lost tests like
# TestACLLeastPrivilege_* (the least-privilege ACL contract) — they did not run.
test-integration: ## Run integration tests (requires Docker; V=1 for -v)
	@printf "\n$(CYAN)=== Running integration tests ===$(NC)\n"
	go test $(GO_TEST_FLAGS) -tags integration ./redis/...

chart-check: ## Validate Helm charts (lint + render)
	@printf "\n$(CYAN)=== Validating Helm charts ===$(NC)\n"
	@if ! command -v helm >/dev/null 2>&1; then \
		printf "$(RED)ERROR: helm not found. Install helm first.$(NC)\n"; \
		exit 1; \
	fi
	@printf "$(CYAN)Linting charts...$(NC)\n"
	helm lint $(CHART_PATH)
	helm lint $(ACTION_CHART_PATH)
	@printf "\n$(CYAN)Rendering charts...$(NC)\n"
	@helm template kretto $(CHART_PATH) >/dev/null && printf "$(GREEN)✓ kretto rendered$(NC)\n"
	@helm template kretto-action $(ACTION_CHART_PATH) --namespace kretto >/dev/null && printf "$(GREEN)✓ kretto-action rendered$(NC)\n"
	@printf "\n$(CYAN)Checking CRD sync...$(NC)\n"
	@drift=0; \
	for f in $(CRD_OUTPUT)/*.yaml; do \
		[ -f "$$f" ] || continue; \
		base=$$(basename "$$f"); \
		if ! diff -q "$$f" "$(CHART_CRD_PATH)/$$base" >/dev/null 2>&1; then \
			printf "  $(RED)✗ CRD drift: %s (run 'make chart-crds')$(NC)\n" "$$base"; \
			drift=1; \
		fi; \
	done; \
	if [ $$drift -eq 0 ]; then \
		printf "  $(GREEN)✓ CRDs in sync$(NC)\n"; \
	else \
		printf "$(RED)✗ CRD drift detected — run 'make chart-crds'$(NC)\n"; \
		exit 1; \
	fi
	@printf "\n$(GREEN)✓ Helm chart validation complete!$(NC)\n"

chart-unittest: ## Run Helm chart unit tests (requires the helm-unittest plugin)
	@printf "\n$(CYAN)=== Running Helm chart unit tests ===$(NC)\n"
	@if ! helm plugin list 2>/dev/null | grep -q '^unittest'; then \
		printf "$(RED)ERROR: helm-unittest plugin not found.$(NC)\n"; \
		printf "$(YELLOW)Install: helm plugin install https://github.com/helm-unittest/helm-unittest.git --version 1.3.0$(NC)\n"; \
		exit 1; \
	fi
	helm unittest --strict $(CHART_PATH) $(ACTION_CHART_PATH)
	@printf "$(GREEN)✓ Helm chart unit tests passed$(NC)\n"

chart-crds: ## Sync generated CRDs into Helm chart
	@printf "\n$(CYAN)=== Syncing CRDs into Helm chart ===$(NC)\n"
	@mkdir -p $(CHART_CRD_PATH)
	@for f in $(CRD_OUTPUT)/*.yaml; do \
		[ -f "$$f" ] || continue; \
		cp "$$f" "$(CHART_CRD_PATH)/"; \
		printf "  $(GRAY)Synced: %s$(NC)\n" "$$(basename $$f)"; \
	done
	@printf "$(GREEN)✓ CRDs synced to $(CHART_CRD_PATH)$(NC)\n"

clean: ## Clean all generated files
	@printf "\n$(CYAN)=== Cleaning ===$(NC)\n"
	@printf "$(GRAY)Removing generated deepcopy files...$(NC)\n"
	@find . -name "zz_generated.*" -delete 2>/dev/null || true
	@printf "$(GRAY)Removing UI build output...$(NC)\n"
	@rm -rf $(UI_DIST) 2>/dev/null || true
	@printf "$(GRAY)Removing generated CRD files...$(NC)\n"
	@rm -f $(CRD_OUTPUT)/*.yaml 2>/dev/null || true
	@printf "$(GRAY)Removing generated webhook files...$(NC)\n"
	@rm -rf $(WEBHOOK_OUTPUT)/* 2>/dev/null || true
	@printf "$(GREEN)✓ Cleaned all generated files$(NC)\n"
