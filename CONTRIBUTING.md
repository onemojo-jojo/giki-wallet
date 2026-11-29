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

Lint and production build are **not** required PR gates yet because **`main` currently fails them**:

| Check | Command (from `frontend/`) | Status on `main` (baseline) |
|-------|----------------------------|-----------------------------|
| ESLint | `npm run lint` | **Fails** — on the order of **~121** reported problems |
| TypeScript + Vite build | `npm run build` | **Fails** — existing TypeScript errors |

Run these locally before large frontend work so you know what you are touching:

```bash
cd frontend
npm ci
npm run lint
VITE_API_URL=/api npm run build
```

**Diagnostic — Frontend lint and build** runs `npm ci`, unit tests (`npm test`), lint, and production build on a schedule (03:00 UTC) and via **workflow_dispatch**; it is **not** triggered on pull requests or pushes to `main`. Lint/build failures there are expected until the baseline is fixed; unit tests are expected to pass. Do not claim lint/build are green in PR descriptions if you have not verified them.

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
| **Diagnostic — Frontend lint and build** | `ci-frontend.yml` | Schedule (03:00 UTC daily) and `workflow_dispatch` only — **not** on PR or push | From `frontend/`: `npm ci`, `npm test`, `npm run lint`, `npm run build` | **Informational / diagnostic**; non-gating until frontend baseline is fixed and triggers are reconsidered |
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