.PHONY: dev test image

# README.md says where the address and the token come from.
dev: ## Run it here against your own Servera
	@test -n "$$SERVERA_EXTENSION_URL" -a -n "$$SERVERA_EXTENSION_TOKEN" || { echo "Set SERVERA_EXTENSION_URL and SERVERA_EXTENSION_TOKEN"; exit 1; }
	@mkdir -p data
	DATA_DIR=data go run .

test: ## With a Servera and a Hetzner made for tests
	go vet ./...
	go test -race ./...

image: ## Build the image, and see that it starts
	docker build -t extension-temporary-build-servers:test .
	docker run --rm extension-temporary-build-servers:test 2>&1 | grep -q SERVERA_EXTENSION_
