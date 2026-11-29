.PHONY: check check-browser check-db check-deploy check-ui fmt vet test web web-check build smoke clean

# Everything that needs neither Docker nor a browser.
check: web-check web fmt vet test build

fmt:
	@test -z "$$(gofmt -l cmd internal web/embed.go)" || { gofmt -l cmd internal web/embed.go; exit 1; }

vet:
	go vet ./...

test:
	go test -race ./...

web/node_modules: web/package.json web/package-lock.json
	cd web && npm ci --no-fund --no-audit
	@touch $@

web-check: web/node_modules
	cd web && npm run --silent typecheck && npm test --silent

web: web/node_modules
	cd web && npm run --silent build

build: web
	CGO_ENABLED=0 go build -trimpath -o bin/sweepy ./cmd/sweepy

# Tests with a real PostgreSQL. Needs Docker.
check-db:
	./scripts/check-db.sh

# Tests of the protocol in real browsers. Needs Chrome and Firefox; see web/check-browser.mjs.
check-browser: web/node_modules
	cd web && node check-browser.mjs

# Scenarios of the interface in real browsers. Needs Docker, Chrome and the Firefox of Playwright:
# (cd web && npx playwright-core install firefox). See web/check-ui.mjs.
check-ui: build
	./scripts/check-ui.sh

# Deploys "deploy" on a stand and checks it from all sides. Needs Docker and a privileged container.
check-deploy:
	./scripts/check-deploy.sh

# Needs Docker and free ports 8080 and 8081. Uses its own project and removes it afterwards.
smoke:
	./scripts/smoke.sh

clean:
	rm -rf bin web/dist/create web/dist/public
