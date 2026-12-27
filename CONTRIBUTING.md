# Contributing to GIKI Wallet

Thank you for improving the project. Keep changes small, reviewable, and focused on one topic.

## Branch and pull requests

1. Branch from an up-to-date `main` (e.g. `feature/short-description` or `fix/issue-123-summary`).
2. Open a pull request **into `main`** with a clear description and test notes.
3. **Human review and human merge are required.** Do not expect bots or CI to merge or approve your PR.
4. **CI does not deploy** and does not auto-merge. Production deploys are handled separately (see `.github/workflows/deploy.yml` on `main`).

### Scope

- **One concern per PR** when possible (feature, fix, or infra).
- **Do not reformat unrelated files.** Formatting debt on `main` is being addressed incrementally, not in drive-by commits.

## Line endings and editors

- Repository policy: **UTF-8**, **LF** in version control for text files.
- **`.editorconfig`** sets editor defaults (tabs for Go via `gofmt`; 2 spaces for YAML/JSON/TS/JS).
- **`.gitattributes`** uses `text=auto` and explicit `binary` rules **without** forcing a global `eol=lf` rewrite of the entire tree. Avoid `git add --renormalize` unless the maintainers agree to a dedicated migration PR.
- On Windows, `core.autocrlf=true` is common. After pulling, if Git only shows mass line-ending changes with **no real diff**, reset those paths instead of committing noise.

## Go (backend)

Formatting is **`gofmt`** (tabs, standard Go layout). **Format only the Go files you change** in your PR:

```bash
cd backend
# After editing files:
gofmt -w path/to/changed.go
gofmt -l path/to/changed.go   # should print nothing when clean
```

PR CI (**CI — Backend**) runs `gofmt` on **changed** `backend/**/*.go` files in the PR, plus:

```bash
cd backend
go vet ./...
go test ./... -count=1
```

Integration tests that need a database are skipped unless `TEST_DATABASE_URL` is set locally.

Race detector tests run on a schedule / manually (**Nightly — Backend race detector**), not on every PR.

## Frontend

Frontend lint is **not** a required PR gate yet because **`main` currently fails it**. The production build remains diagnostic in CI until the baseline is treated as clean:

| Check | Command (from `frontend/`) | Status on `main` (baseline) |
|-------|----------------------------|-----------------------------|
| ESLint | `npm run lint` | **Fails** — on the order of **~121** reported problems |
| TypeScript + Vite build | `npm run build` | Local Windows runs have reported TypeScript errors; Ubuntu CI in `wallet-regression.yml` completed the production build |

Run these locally before large frontend work so you know what you are touching:

```bash
cd frontend
npm ci
npm run lint
VITE_API_URL=/api npm run build
```

**CI — Frontend tests** runs `npm ci` and unit tests (`npm test`) on pull requests targeting `main`. **Wallet regression checks** (`wallet-regression.yml`) also run frontend unit tests, diagnostic lint, and the production build on pull requests, `workflow_dispatch`, and the daily schedule. Lint uses `continue-on-error: true`. The production build uses `if: always()`, so it still runs when lint fails. Lint remains a known failing baseline until it is fixed; do not claim lint is green in PR descriptions if you have not verified it.

## Local checklist (before opening a PR)

**Backend change:**

```bash
cd backend
gofmt -l <your changed .go files>
go vet ./...
go test ./... -count=1
```

**Frontend change:** run lint/build if your PR touches frontend; document known failures if you are not fixing the whole baseline.

**Infra / docs only:** run any checks relevant to what you changed.

## Never commit

- Secrets, API keys, tokens, or production credentials
- `.env` or other local environment files with secrets
- `backend/coverage`, `coverage.out`, or other generated coverage output
- `lint-output*.txt`, `node_modules/`, `dist/`, or other local build artifacts
- Ad-hoc dumps of customer or user data

Use environment variables and platform secret stores for deploys and CI.

## CI summary

These workflows live under `.github/workflows/`. **Which checks block merges is controlled in GitHub repository or organization settings** (branch protection, rulesets, required status checks). Nothing here auto-configures those rules. Until an administrator adds required checks, workflows may still run on events below but **will not necessarily block** pull requests.

| Workflow (`name:`) | File | Triggers | What it does | Intended role |
|--------------------|------|----------|--------------|---------------|
| **CI — Backend** | `ci-backend.yml` | Pull requests and pushes to `main` | `gofmt` on **changed** `backend/**/*.go` files, `go vet ./...`, `go test ./...` with coverage artifact | **Intended required PR gate** for backend changes (enable in GitHub settings after merge) |
| **CI — Frontend tests** | `ci-frontend-tests.yml` | Pull requests targeting `main` | From `frontend/`: `npm ci`, `npm test` | **Intended required PR gate** for frontend unit tests |
| **Wallet regression checks** | `wallet-regression.yml` | Pull requests, `workflow_dispatch`, and schedule (21:00 UTC / 02:00 Asia/Karachi) | Backend PostgreSQL checks plus frontend `npm ci`, tests, diagnostic lint, and production build (`if: always()` after lint) | Existing regression coverage; frontend lint and build remain diagnostic until the baseline is clean |
| **Nightly — Backend race detector** | `nightly.yml` | Schedule (02:00 UTC daily) and `workflow_dispatch` | `go test ./... -race` in `backend/` | **Informational** race and regression signal |
| **Diagnostic — Backend PostgreSQL integration** | `ci-backend-integration.yml` | `workflow_dispatch` only | PostgreSQL 17 service, Goose migrations on `backend/sql/schema`, selected transport integration tests | **Informational**; optional DB signal, not a PR gate |
| **CodeQL** | `codeql.yml` | Pull requests and pushes to `main`, weekly schedule (Mondays 06:00 UTC), and `workflow_dispatch` | Security analysis: Go (`go build ./...` in `backend/`) and JavaScript/TypeScript (`frontend/`) | **Security scan**; may be marked required by administrators |
| **Dependency Review** | `dependency-review.yml` | Pull requests targeting `main` | Dependency Review action; **fails on severity `high` or greater** | **Security / dependency gate** on PRs; may be marked required by administrators |

### Deployment (separate from CI)

| Workflow (`name:`) | File | Triggers | What it does | Role |
|--------------------|------|----------|--------------|------|
| **Build & Deploy** | `deploy.yml` | Push to `main` and `workflow_dispatch` | Builds Docker images and **pushes to GitHub Container Registry (GHCR)** (backend, frontend, nginx, migrations) | **Release pipeline** — not invoked by the CI workflows above and **not** run on pull request events |

Production image publish is **not** part of PR CI. Merging to `main` can still trigger **Build & Deploy** alongside other pushes to `main`.

### Dependabot

Configuration: `.github/dependabot.yml` (weekly on **Mondays**):

- **gomod** — `backend/`
- **npm** — `frontend/`
- **github-actions** — repository root (`.github/workflows/`)

Dependabot opens grouped minor/patch update pull requests. **Dependabot alerts and security updates** must still be enabled under repository **Settings** by an administrator.

Questions or intent for larger changes: open an issue or discuss in the PR before a large diff.