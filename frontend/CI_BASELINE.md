# Frontend CI Baseline

Baseline checked: 2026-12-22

## Automated pull-request checks

The `CI - Frontend tests` workflow runs `npm ci` and `npm test` on pull requests targeting `main`.

Frontend lint and production build remain diagnostic-only in `ci-frontend.yml`. They run manually or on the scheduled workflow and do not block pull requests.

## Local verification

Environment: Windows, Node.js v22.13.0, npm 10.9.2.

| Check | Result |
|---|---|
| `npm ci` | Passed |
| `npm test` | Passed: 10 test files, 50 tests |
| `npm run lint` | Failed: 118 problems (112 errors, 6 warnings) |
| `npm run build` | Failed: 8 TypeScript errors |

### Lint baseline

The lint run reports 118 problems across existing frontend code, including unused imports and variables, explicit `any` usage, React hook issues, and other existing ESLint violations.

### TypeScript build baseline

The Windows build reports errors involving:

- `Footer.tsx` and the `footer` directory.
- `Navbar.tsx` and the `navbar` directory.
- Case-only path differences and unresolved exports.

The reported layout files have no differences from `origin/main` in this PR branch. These errors were observed on Windows; they have not been independently verified on the Ubuntu CI runner.

## Scope

These baseline findings are recorded rather than fixed in this CI-focused change. Application-wide lint cleanup and unrelated frontend build repairs should be handled separately.

Re-run the checks after frontend baseline remediation before making lint or build required pull-request checks.
