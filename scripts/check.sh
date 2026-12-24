#!/usr/bin/env bash
# Shared local/CI gates. Dependency installation is explicit and separate.
set -euo pipefail
repo=$(cd -- "$(dirname -- "$0")/.." && pwd)
cd "$repo"
case "${1:-all}" in
  evolution-space)
    go -C evolution-space/backend build -mod=readonly ./...
    go -C evolution-space/backend vet -mod=readonly ./...
    go -C evolution-space/backend test -mod=readonly -race ./...
    ;;
  evolution-space-frontend)
    npm --prefix evolution-space/frontend run lint
    npm --prefix evolution-space/frontend run build
    npm --prefix evolution-space/frontend run typecheck
    ;;
  evolution-space-browser)
    # Optional second argument selects one Playwright project (browser).
    npm --prefix evolution-space/frontend run test:browser -- ${2:+--project="$2"}
    ;;
  studio)
    go -C volumes-studio/backend build -mod=readonly ./...
    go -C volumes-studio/backend vet -mod=readonly ./...
    go -C volumes-studio/backend test -mod=readonly -race ./...
    node --test volumes-studio/tests/contract/*.test.mjs
    ;;
  studio-frontend)
    npm --prefix volumes-studio/frontend run lint
    npm --prefix volumes-studio/frontend test
    npm --prefix volumes-studio/frontend run build
    npm --prefix volumes-studio/frontend run typecheck
    ;;
  evolution-browser)
    # Every frontend these real-process gates serve is built here, so the gate
    # does not depend on an earlier job or step having built Studio.
    npm --prefix admin-frontend run build
    npm --prefix evolution-space/frontend run build
    npm --prefix volumes-studio/frontend run build
    ADMIN_EVOLUTION_BROWSER_TEST=1 go -C orchestrator test -mod=readonly -tags integration ./internal/producthttp -run '^TestNativeGenerationRealProcesses/backfill$' -count=1
    go -C orchestrator test -mod=readonly -tags integration ./internal/producthttp -run '^TestNativeMultiGroupRealProcesses$' -count=1
    ADMIN_EVOLUTION_MANUAL_TEST=1 go -C orchestrator test -mod=readonly -tags integration ./internal/producthttp -run '^TestNativeManualRunRealProcesses$' -count=1
    ADMIN_EVOLUTION_CONFIG_TEST=1 go -C orchestrator test -mod=readonly -tags integration ./internal/producthttp -run '^TestNativeGenerationRealProcesses/backfill$' -count=1
    go -C orchestrator test -mod=readonly -tags integration ./internal/producthttp -run '^(TestNativeDynamicBudgetFailureRealProcesses|TestNativeToolCheckpointRealProcesses)$' -count=1
    EVOLUTION_SPACE_DYNAMIC_BROWSER_TEST=1 go -C orchestrator test -mod=readonly -tags integration ./internal/producthttp -run '^TestNativeDynamicInspectionRealProcesses$' -count=1
    EVOLUTION_SPACE_NUMBERED_RETRY_BROWSER_TEST=1 go -C orchestrator test -mod=readonly -tags integration ./internal/producthttp -run '^TestNativeNumberedRetryRealProcesses$' -count=1
    EVOLUTION_SPACE_TOOLS_BROWSER_TEST=1 go -C orchestrator test -mod=readonly -tags integration ./internal/producthttp -run '^TestNativeToolInspectionRealProcesses$' -count=1
    EVOLUTION_SPACE_RETENTION_BROWSER_TEST=1 go -C orchestrator test -mod=readonly -tags integration ./internal/producthttp -run '^TestNativeArtifactRetentionRealProcesses$' -count=1
    STUDIO_TEST_EVALUATION_BROWSER=1 go -C orchestrator test -mod=readonly -tags integration ./internal/producthttp -run '^TestStudioPermissionProvisioningRealProcesses$' -count=1
    ADMIN_EVOLUTION_UPGRADE_TEST=1 go -C orchestrator test -mod=readonly -tags integration ./internal/producthttp -run '^TestNativeGenerationRealProcesses/browser-retry$' -count=1
    ;;
  studio-browser)
    "$0" studio-browser-suite
    "$0" studio-integration
    ;;
  studio-browser-suite)
    # Optional second argument selects one Playwright project (browser).
    npm --prefix volumes-studio/frontend run test:browser -- ${2:+--project="$2"}
    ;;
  studio-integration)
    # Six groups of real-process tests. Without a second argument all run,
    # in this order; with one, only the named groups, comma-separated. CI
    # runs the modes and the evaluations as two entries of the integration
    # job, each entry paying again for its setup, so a finer split would
    # shorten the longest entry by less than it adds.
    integration_test() {
      go -C orchestrator test -mod=readonly -tags integration ./internal/producthttp -run "$1" -count=1
    }
    integration_evaluation() {
      STUDIO_TEST_EVALUATION_BROWSER=1 integration_test "$1"
    }
    groups=${2:-modes,required,policy,manual-path,comparative,replacement}
    group=
    for group in ${groups//,/ }; do
      case $group in
        modes) integration_test '^TestNativeGenerationRealProcesses$' ;;
        required) STUDIO_TEST_EVALUATION_CANCEL=1 integration_evaluation '^Test(RequiredEvaluation|PartialCompositionEvaluation|ReviewedRevertEvaluation)RealProcesses$' ;;
        policy) integration_evaluation '^TestEvaluationPolicyRealProcesses$' ;;
        manual-path) integration_evaluation '^TestManualPathEvaluationRealProcesses$' ;;
        comparative) integration_evaluation '^TestComparativeEvaluationRealProcesses$' ;;
        replacement) integration_evaluation '^TestEvaluationReplacementRealProcesses$' ;;
        *) echo "studio-integration: unknown group '$group'" >&2; exit 2 ;;
      esac
    done
    ;;
  source)
    python3 scripts/check-public-docs.py
    scripts/check-lockfile-registry.sh
    scripts/check-lockfile-registry.sh admin-frontend/package-lock.json
    scripts/check-lockfile-registry.sh volumes-studio/frontend/package-lock.json
    scripts/check-lockfile-registry.sh evolution-space/frontend/package-lock.json
    scripts/check-lockfile-registry.sh orchestrator/internal/runtimerelease/package-lock.json
    while IFS= read -r -d '' script; do bash -n "$script"; done < <(git ls-files -z '*.sh')
    python3 -m unittest discover -s scripts/tests -p 'test_*.py'
    ;;
  backend)
    go -C contracts test -mod=readonly ./...
    # Native RPC tests need Node; do not silently skip them on a Go-only runner.
    command -v node >/dev/null
    command -v python3 >/dev/null
    # Go runtime tests run the native JS suites with the pinned v1 build patches.
    go -C orchestrator build -mod=readonly ./...
    go -C orchestrator vet -mod=readonly ./...
    go -C orchestrator test -mod=readonly ./...
    # Compile every privileged test without executing it on a shared runner.
    go -C orchestrator test -mod=readonly -tags khoraintegration -run '^$' ./...
    go -C orchestrator test -mod=readonly -tags webintegration -run '^$' ./internal/edge
    go -C orchestrator test -mod=readonly -tags khoraintegration -run '^TestMixed(PercentilesUseNearestRank|ProjectionObservationIsIndependentAndRequiresReady)$' ./internal/application
    ;;
  race)
    command -v node >/dev/null
    # Ordinary backend runs the full cancellation stress; race keeps all tests
    # but uses its bounded iteration count and allows slow instrumented SQLite.
    # Optional "N/TOTAL" runs one shard: shard 0 takes the small packages, and
    # the product package's tests are spread round-robin over every shard.
    shard=${2:-0/1}; index=${shard%/*}; total=${shard#*/}
    if [[ ! $index =~ ^[0-9]+$ || ! $total =~ ^[1-9][0-9]*$ || $index -ge $total ]]; then
      echo "race shard must be N/TOTAL with 0 <= N < TOTAL" >&2; exit 2
    fi
    if [[ $index -eq 0 ]]; then
      go -C orchestrator test -mod=readonly -race -short -timeout 30m ./internal/agentrunner ./internal/runtimerelease
    fi
    tests=$(go -C orchestrator test -mod=readonly -list '.*' ./internal/product | grep -E '^(Test|Example|Fuzz)' | awk -v i="$index" -v n="$total" '(NR-1)%n==i' | paste -sd'|' -)
    if [[ -n $tests ]]; then
      go -C orchestrator test -mod=readonly -race -short -timeout 30m -run "^($tests)\$" ./internal/product
    fi
    ;;
  frontend-lint)
    npm --prefix frontend run lint
    npm --prefix admin-frontend run lint
    ;;
  frontend-unit)
    npm --prefix frontend test
    npm --prefix admin-frontend test
    ;;
  frontend-build)
    for frontend in frontend admin-frontend; do
      npm --prefix "$frontend" run build
      npm --prefix "$frontend" run typecheck:built
    done
    ;;
  frontend-ui)
    npm --prefix frontend run test:ui:built
    npm --prefix admin-frontend run test:ui:built
    ;;
  frontend-edge)
    go -C orchestrator test -mod=readonly -tags webintegration ./internal/edge -run TestProductionFrontendBoundary -count=1
    ;;
  frontend)
    "$0" frontend-lint
    "$0" frontend-unit
    "$0" frontend-build
    "$0" frontend-ui
    "$0" frontend-edge
    ;;
  all)
    "$0" source
    "$0" evolution-space
    "$0" evolution-space-frontend
    "$0" evolution-space-browser
    "$0" studio
    "$0" studio-frontend
    "$0" studio-browser
    "$0" evolution-browser
    "$0" backend
    "$0" frontend
    ;;
  *) echo 'Usage: scripts/check.sh [source|evolution-space|evolution-space-frontend|evolution-space-browser [project]|evolution-browser|studio|studio-frontend|studio-browser|studio-browser-suite [project]|studio-integration [groups]|backend|race [N/TOTAL]|frontend|frontend-lint|frontend-unit|frontend-build|frontend-ui|frontend-edge|all]' >&2; exit 2 ;;
esac
