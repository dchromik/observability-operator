# Tasks

Landed increments are checked and were verified as described. Unchecked tasks are
the remaining work before this change can be archived. Commits referenced below are
on branch `OU-1598-single-monitoring-plugin`.

## 1. Shared frontend core

- [x] 1.1 Implement deterministic placement merging with conflict attribution and verify table-driven tests cover all 16 presence combinations, toleration deduplication, order independence and no input aliasing (`shared_placement.go`, `shared_placement_test.go`)
- [x] 1.2 Implement the pure shared-state renderer over resolved contributors and verify tests cover the nil-state/errors distinction, duplicate contributors, adding/removing contributors and merged Deployment/Service input (`shared_state.go`, `shared_state_test.go`)
- [x] 1.3 Merge features, `config.yaml` sections, proxies and frontend RBAC targeting `monitoring-sa`, and verify tests cover flag unions, `backend`/`loki` retargeting, external backend preservation, tenant-role exclusion and conflicting aliases/TLS (`shared_state_test.go`)
- [x] 1.4 Treat a CR with every optional Monitoring section absent or invalid as inactive, while a configured-but-disabled section stays a valid base-feature contributor, and verify both cases in tests (`shared_state_test.go`, `shared_gating_test.go`)

## 2. Controller routing and lifecycle

- [x] 2.1 Add explicit `SharedDeployment` matrix gating, enable Monitoring only, and verify matrix tests keep every other signal on the legacy path (`compatibility_matrix.go`, `compatibility_matrix_test.go`)
- [x] 2.2 Implement list-all planning and shared status calculation, and verify tests cover deleting/absent/invalid contributors, mixed plans, placement scoping, status idempotence and preserved conditions (`shared_plan.go`, `shared_status.go`, their tests)
- [x] 2.3 Implement the guarded shared policy updater, shared updater and owned deleter, and verify tests cover legacy conversion, exact owner replacement, UID/resource-version guards, spoofed ownership, races and admission changes (`pkg/reconciler`)
- [x] 2.4 Wire shared reconciliation ahead of the requested CR's not-found/deletion returns, run legacy and shared paths independently, and verify fake-client controller tests for mixed paths, missing requests and failure isolation (`controller.go`, `shared_controller.go`, `shared_reconcile.go`)
- [x] 2.5 Gate ConsolePlugin publication and obsolete per-type frontend retirement on a current Available Deployment, and verify tests cover pending/available rollout, renamed CR cutover, registration migration, guarded deletion and backend preservation (`shared_reconcile.go`, `shared_cleanup.go`)
- [x] 2.6 Implement disabled/last-contributor teardown with an uncached re-list, preflight ownership checks, deregistration before deletion and a legacy-Monitoring block, and verify tests cover re-enable races, stale empty plans, interrupted deletes and concurrent console edits (`shared_teardown.go`)
- [x] 2.7 Mark copied frontend RBAC and retire it only after a full rollout, and verify tests cover all four RBAC kinds, desired/unmarked/other-namespace preservation, changed contributor snapshots and changed candidate metadata (`shared_rbac.go`)
- [x] 2.8 Reconcile one shared Korrel8r instance owned by its users, and verify tests cover user removal, Logging-only non-creation, legacy-routed TroubleshootingPanel, disagreeing configurations and the shared service account (`shared_korrel8r.go`)

## 3. Verification of landed behavior

- [x] 3.1 Run `COO_ENVTEST=1 go test -mod=readonly -race ./pkg/controllers/uiplugin ./pkg/reconciler -count=1`, `make test-unit`, `go vet ./pkg/controllers/uiplugin/... ./pkg/reconciler/...` and `git diff --check`, and record the passing result
- [x] 3.2 Add isolated API-server tests for native SSA, immutable selector takeover, Service cluster-IP preservation, exact owner replacement, availability-gated registration and Perses enable/disable, and verify they pass with `COO_ENVTEST=1` (`shared_envtest_test.go`)
- [x] 3.3 Fix cluster-scoped RBAC identity handling exposed by the API-server tests and verify `TestObsoleteFrontendObjectsTreatClusterRBACAsClusterScoped` fails without the fix and passes with it (`b5fd0d59`)
- [ ] 3.4 Obtain a working `make lint` run for the touched packages (the installed linter cannot decode export-data version 5 from the local Go toolchain) and verify it reports no findings

## 4. Real-cluster validation

- [ ] 4.1 Execute the pre-flight and install steps of `docs/design/single-monitoring-plugin-validation-runbook.md` on a throwaway OpenShift cluster, and verify no shared object or console registration appears before a `UIPlugin` CR exists
- [ ] 4.2 Validate fresh install and renamed/in-place cutover including immutable selectors, Service allocation, exact ownership, GC and legacy finalizer removal, and verify the expected objects and ordering from runbook scenarios 2.1 and 2.2
- [ ] 4.3 Validate disabled/last-contributor teardown, placement-conflict retention and interrupted cutover, and verify runbook scenarios 2.3, 2.4 and 2.5
- [ ] 4.4 Validate Perses against its real CRD/admission/operator and marked RBAC retirement with a second shared signal, and verify runbook scenarios 2.6 and 2.7
- [ ] 4.5 Validate manual rollback and the post-run console diff, and verify runbook scenarios 2.8 and 3 leave only Console metadata drift
- [ ] 4.6 Resolve the Logging/Korrel8r Loki-permission question and the OpenShift 5.x CMO coexistence question, and record the answers in `design.md`
- [ ] 4.7 Validate the merged plugin runtime contract and per-signal timeouts with an image containing monitoring-plugin branch `OU-1598-per-signal-query-timeouts`, and verify each signal's configured timeout, explicit `0s` versus omission, and that omitting the top-level timeout disables the shared server timeout

## 5. E2E and documentation

- [ ] 5.1 Add E2E coverage for fresh install and upgrade without configuration loss, and verify it passes on the project's OpenShift E2E environment (`test/e2e/`)
- [ ] 5.2 Add E2E coverage for deleting signals in different orders, last-contributor cleanup and interrupted reconciliation, and verify the expected console registrations and object sets
- [x] 5.3 Remove the obsolete original draft `docs/design/single-monitoring-plugin-deployment.md` after confirming its durable content lives in this change, and verify no repository file links to it
- [x] 5.4 Remove the historical handoff `docs/design/single-monitoring-plugin-deployment-handoff.md` after folding its runtime contract, ticket and branch references into this change, and verify no repository file links to it

## 6. Migrate remaining signals

- [ ] 6.1 Enable Logging in the compatibility matrix after its lifecycle, tenant-role and Korrel8r readiness are validated, and verify the migration test plus Logging-only cluster case
- [ ] 6.2 Enable TroubleshootingPanel after Logging/backend readiness is confirmed, and verify shared Korrel8r, legacy registration migration and teardown
- [ ] 6.3 Enable DistributedTracing once a merged image ships tracing and the timeout contract is available, and verify its RBAC retirement and cutover
- [ ] 6.4 Verify matrix and lifecycle tests still keep unsupported or not-yet-enabled signals on the legacy path and that no signal can select the shared path accidentally

## Workflow follow-up

- Archive the change after the branch is merged, real-cluster validation is recorded, and the remaining E2E/signal-migration tasks are complete or explicitly deferred.
- Verify the archived `uiplugin-shared-deployment` capability spec is present under `openspec/specs/`.
