# OU-1598 cluster validation runbook

Operational checklist for validating the single shared monitoring-plugin deployment
(behavior specified in `openspec/changes/single-monitoring-plugin-deployment/`) on a
**throwaway OpenShift cluster**. Everything here is manual: no automated E2E covers
this yet, and the UIPlugin E2E suite is skipped on non-OpenShift clusters
(`test/e2e/uiplugin_test.go`), so a kind cluster cannot validate it.

## Do not use a shared or in-use cluster

Every step below writes cluster-scoped state. In particular:

- `consoles.operator.openshift.io/cluster` `spec.plugins` is global: registering or
  deregistering a plugin changes what every user's console loads.
- A Monitoring `UIPlugin` CR with `clusterHealthAnalyzer.enabled` or
  `incidents.enabled` adds a Role and RoleBinding named
  `monitoring-alertmanager-view` / `alertmanager-view-rolebinding` **inside
  `openshift-monitoring`**, plus cluster-scoped bindings (`cluster-monitoring-view`,
  `system:auth-delegator`) for the frontend service account.
- Installing COO adds the `observability.openshift.io` and `monitoring.rhobs` CRDs
  and an operator Deployment in its own namespace.

Use a spare cluster (another sandbox, `cluster-bot`, or a dedicated OCP
installation). If a cluster is needed for unrelated work, use it first.

### Names that are already taken on OCP 5.x

CMO ships the merged plugin as `monitoring-plugin` in `openshift-monitoring`. COO
registers `monitoring-console-plugin` (see `getBasePluginInfo` and
`pluginTypeToConsoleName`). They are different ConsolePlugins, so COO never
deregisters or retargets CMO's. Validate that this holds, but do not expect COO to
replace CMO's plugin. Expect **two** monitoring-related entries in
`console.spec.plugins` while a COO Monitoring UIPlugin exists.

## 0. Pre-flight snapshot

Run before installing anything and keep the output out of the repo.

```sh
NS=${COO_NAMESPACE:-operators}   # default of the Makefile variable
SNAP=$HOME/ou1598-snapshots/$(date +%Y%m%d-%H%M%S); mkdir -p "$SNAP"

oc get clusterversion version -o yaml            >"$SNAP/clusterversion.yaml"
oc get console.operator.openshift.io cluster -o yaml >"$SNAP/console.yaml"
oc get consoleplugins -o yaml                    >"$SNAP/consoleplugins.yaml"
oc get deploy -n openshift-monitoring            >"$SNAP/monitoring-deployments.txt"
oc get crd | grep -E 'uiplugin|monitoring\.rhobs|observability\.openshift\.io' >"$SNAP/crds.txt"
oc get csv -A                                    >"$SNAP/csv.txt"
oc get uiplugins.observability.openshift.io -A   2>/dev/null >"$SNAP/uiplugins.txt"
oc get pods -A | grep -i observability-operator   >"$SNAP/operator-pods.txt" || true
echo "$SNAP"
```

Record, at minimum:

- `console.spec.plugins` list (expected on a fresh 5.x cluster:
  `["networking-console-plugin","monitoring-plugin"]`).
- Whether the COO CRDs already exist (they must not).

## 1. Install the branch build

```sh
make operator          # build
make deploy            # image + bundle + operator-sdk run bundle into $COO_NAMESPACE
```

`make deploy` pushes images; point `IMG`/`BUNDLE_IMG` at a registry the cluster can
pull from. Running the operator outside the cluster is not supported for this
validation: the shared path needs the CRDs and the `--openshift.enabled` flag, which
the bundle sets.

After install:

```sh
oc get csv -n "$NS"
oc get deploy -n "$NS"
oc get consoleplugins | grep -c monitoring-console-plugin   # expect 0 until a CR exists
```

**Expected:** no `Deployment`, `Service`, `ServiceAccount`, `ConfigMap`,
`ConsolePlugin` or console registration appears, and `console.spec.plugins` is
unchanged. The shared controllers do nothing without a `UIPlugin` CR: reconcile is
event-driven, so an empty cluster produces no writes at all.

If this step already changes `console.spec.plugins`, stop and investigate before
continuing.

## 2. Scenario matrix

Run these in order, checking the "expect" column against the cluster. Each entry
lists the state that must be true afterwards, not the mechanism.

### 2.1 Fresh install, canonical name

```sh
oc apply -f - <<'EOF'
apiVersion: observability.openshift.io/v1alpha1
kind: UIPlugin
metadata:
  name: monitoring
  annotations:
    observability.openshift.io/api-support: GeneralAvailability
spec:
  type: Monitoring
  monitoring:
    perses:
      enabled: true
EOF
```

Expect, in `$NS`:

- Deployment/Service `monitoring`, ServiceAccount `monitoring-sa`,
  ConfigMap `monitoring-config`, ConsolePlugin `monitoring-console-plugin`,
  frontend NetworkPolicy allowing 9443/9444/9445.
- The Deployment is **not** `Available` at first: publication and console
  registration wait for the rollout. `monitoring-console-plugin` must not appear in
  `console.spec.plugins` while the Deployment is pending.
- After the rollout: ConsolePlugin exists, has a non-controller owner whose UID is
  the `monitoring` UIPlugin, points at Service `monitoring`, and
  `console.spec.plugins` contains `monitoring-console-plugin`.
- `oc get uiplugin monitoring -o jsonpath='{range .status.conditions[*]}{.type}={.status} {end}'`
  shows `Available=True`, `Reconciled=True`.
- Perses objects (`perses` Deployment/SA, dashboards, global datasource) exist and
  are owned by the CR.

### 2.2 Renamed CR (cutover from a legacy-named frontend)

Repeat 2.1 with `metadata.name: custom-monitoring` after deleting the `monitoring`
CR, or start from a cluster where COO previously ran the per-CR path.

Expect: the shared `monitoring` Deployment/Service/SA/ConfigMap are created; the
renamed CR's legacy objects (`custom-monitoring`, `custom-monitoring-sa`, ...) are
deleted only **after** the shared Deployment is available and the shared plugin is
registered; no console window where neither plugin is registered. Backend objects
(Perses, health analyzer) survive.

### 2.3 Disabled and last-contributor teardown

```sh
oc patch uiplugin monitoring --type=merge -p '{"spec":{"monitoring":{}}}'
```

Expect: `monitoring-console-plugin` leaves `console.spec.plugins` **before** the
shared frontend objects disappear; the UIPlugin reports `Available=False`; other
console registrations are untouched. Re-applying the previous spec restores
everything (including a fresh rollout).

Then delete the CR entirely and confirm the shared objects are gone and
`console.spec.plugins` is back to the pre-flight value.

### 2.4 Placement conflict must not pick a winner

With two shared-enabled signals (requires temporarily setting
`SharedDeployment: true` for a second type and building an image for it — see
`shared_gating_test.go` for the test-only pattern):

```sh
# CR A: spec.deployment.nodeSelector: {node: a}
# CR B: spec.deployment.nodeSelector: {node: b}
```

Expect: the live Deployment is retained unchanged (no silent winner), and **both**
CRs report `Degraded=True` naming the disputed key.

### 2.5 Interrupted cutover

While the shared Deployment is pending, delete the legacy frontend objects by hand
(`oc delete deploy <cr-name> -n $NS`) and re-run: the reconciler must not delete
desired shared objects or backend objects, and must not deregister a plugin it did
not register.

### 2.6 Perses against the real backend

Perses objects are validated against the real Perses operator/CRD only on a
cluster. Verify: Perses Deployment ready, `PersesDatasource` (global and
namespaced) accepted by admission, dashboards apply without conflict, and disabling
`perses` removes the global datasource but leaves a same-named namespaced
datasource alone (this is the `6c72fb71` regression).

### 2.7 Marked RBAC retirement

With Tracing enabled through a temporary matrix entry, create `monitoring` +
`distributed-tracing` CRs, let the rollout finish, then delete the tracing CR.

Expect: tracing's ClusterRole/ClusterRoleBinding are rebound to `monitoring-sa`,
marked `observability.openshift.io/shared-frontend-rbac: <ns>`, and are deleted only
after the Deployment is fully rolled out (updated + ready, no old replicas). While
the rollout is pending they stay, because old pods may still be serving with them.

### 2.8 Rollback

Rollback is manual and not automated:

```sh
oc delete uiplugins.observability.openshift.io --all     # let teardown run
make undeploy
oc delete crd uiplugins.observability.openshift.io monitoringstacks.monitoring.rhobs ...
```

Expect after rollback: `console.spec.plugins` equals the pre-flight snapshot, no
`monitoring`/`monitoring-sa`/`monitoring-config`/`monitoring-console-plugin`
objects, and a previous COO version can re-create per-type CRs as before. Any
leftover marked RBAC or shared objects indicate a teardown bug — record them.

## 3. Post-run diff

```sh
SNAP2=$HOME/ou1598-snapshots/after; mkdir -p "$SNAP2"
oc get console.operator.openshift.io cluster -o yaml >"$SNAP2/console.yaml"
diff -u "$SNAP/console.yaml" "$SNAP2/console.yaml"
```

The only acceptable difference after a full teardown is `resourceVersion` /
`metadata.generation` drift on the Console object. Any leftover plugin name is a
defect.

## 4. What this runbook does not cover

- Image/runtime contract with the merged plugin (OU-1597) and the per-signal query
  timeouts from `monitoring-plugin` `9e8db10f`; those need an image containing that
  commit.
- Logging tenant-role lifetime and the shared Korrel8r instance. Tenant roles stay
  per-CR by design. The shared Korrel8r instance is implemented (`b983c693`), but
  Logging and TroubleshootingPanel are not enabled in the production matrix; keep
  them legacy until their image and permissions are validated. Validate the shared
  Korrel8r owner/lifetime behavior here, including the open question whether a
  Logging-only contributor needs Loki read permissions that today exist only as
  tenant roles bound to users.
- Garbage collection timing: the tests use fake clients and envtest, neither of
  which runs a GC controller. Verify owner-less shared objects actually disappear.
- OpenShift 5.x coexistence with CMO's `monitoring-plugin`: confirm whether COO's
  Monitoring UIPlugin should even be installed on such a cluster, or whether the
  shared path is meant for 4.22-style clusters only.
