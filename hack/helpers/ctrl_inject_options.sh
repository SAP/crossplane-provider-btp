#!/usr/bin/env bash
# This script injects the provider's controller options (error backoff rate
# limiter, poll interval hook, adaptive poll reset, external-operation and
# reconcile limiter deferral metrics) into Upjet controllers without copying the upstream template.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# Only generated controllers. Searching REPO_ROOT would also rewrite
# zz_controller.go files in nested git worktrees (.kilo/, .scratch/, ...).
CONTROLLER_ROOT="${REPO_ROOT}/internal/controller"

find "${CONTROLLER_ROOT}" -name "zz_controller.go" -print0 | xargs -0 perl -i -0777 -pe \
  's/o tjcontroller\.Options/o internalopts.UpjetOptions/g;
   s/o\.ForControllerRuntime\(\)/o.ForControllerRuntimeWithBackoff()/g;
   my ($gvk) = /name := managed\.ControllerName\((\w+\.\w+_GroupVersionKind)\.String\(\)\)/;
   if (defined $gvk) {
     s/\tif o\.PollJitter != 0 \{\n\t\topts = append\(opts, managed\.WithPollJitterHook\(o\.PollJitter\)\)\n\t\}\n/\topts = append(opts, o.PollReconcilerOptions($gvk.Kind)...)\n/g;
     s/o\.PollReconcilerOptions\(\)/o.PollReconcilerOptions($gvk.Kind)/g;
   }
   die "ctrl_inject_options.sh: poll hook not bound to the registration Kind in $ARGV\n"
     unless defined $gvk && /o\.PollReconcilerOptions\(\Q$gvk\E\.Kind\)/;
   s/managed\.WithExternalConnecter\(/o.WithExternalConnector($gvk.Kind,/g if defined $gvk;
   my $completions = s{
     (return\ ctrl\.NewControllerManagedBy\(mgr\)\.\n[\t ]+Named\(name\)\.
     (?:\n[\t ]+[^\n]+\.)*\n[\t ]+Complete\(ratelimiter\.NewReconciler\(name,\ r,\ )
     o\.(?:GlobalRateLimiter|ManagedRateLimiter\(name\))(\)\))
   }{${1}o.ManagedRateLimiter(name)$2}gx;
   die "ctrl_inject_options.sh: expected one managed limiter completion bound to Named(name) in $ARGV\n"
     unless $completions == 1;
   s/(ctrl "sigs\.k8s\.io\/controller-runtime")/$1\n\tinternalopts "github.com\/sap\/crossplane-provider-btp\/internal\/controller\/options"/ unless /internalopts "github\.com\/sap\/crossplane-provider-btp\/internal\/controller\/options"/;'

# Fail if an upjet change made a substitution above stop matching; otherwise
# Upjet controllers would silently lose the connector wrapper.
# `|| true`: GNU grep >= 3.5 exits 1 from -L when it lists no file, which
# would trip `set -e` in the success case.
missing="$(
  {
    find "${CONTROLLER_ROOT}" -name "zz_controller.go" -exec grep -EL 'o\.WithExternalConnector\([[:alnum:]_]+\.[[:alnum:]_]+_GroupVersionKind\.Kind,' {} + || true
  } | sort -u
)"
if [ -n "${missing}" ]; then
  echo "ctrl_inject_options.sh: connector wrapper not injected into:" >&2
  echo "${missing}" >&2
  exit 1
fi

perl -i -0777 -pe \
  's/controller\.Options/internalopts.UpjetOptions/g;
   s/"github\.com\/crossplane\/upjet\/v2\/pkg\/controller"/internalopts "github.com\/sap\/crossplane-provider-btp\/internal\/controller\/options"/g;' \
  "${REPO_ROOT}/internal/controller/zz_setup.go"

# Fix import ordering after injection
find "${CONTROLLER_ROOT}" -name "zz_controller.go" -print0 | xargs -0 goimports -w
goimports -w "${REPO_ROOT}/internal/controller/zz_setup.go"
