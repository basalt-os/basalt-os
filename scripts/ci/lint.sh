#!/usr/bin/env bash
# Static checks for CI and for local use.
#
#   scripts/ci/lint.sh              run the checks here (needs ShellCheck, rpmlint,
#                                   pykickstart, python3, make; actionlint optional)
#   scripts/ci/lint.sh --container  run them in a throwaway Fedora container that
#                                   has the tools (what CI does)
#
# Checks: `make lint` (shell and Python syntax, ShellCheck, ksvalidator),
# the basalt-nvidia tests, the NVIDIA kernel module alert tests, the basalt-dev tests (scripts/dev/tests),
# ShellCheck on the CI scripts, the basalt-llm model selection tests, the upload.sh tests
# (a local fake S3 endpoint), the repository metadata expiry and renewal tests, the AppStream metadata
# and catalog tests, rpmlint on every package spec (filters in
# scripts/ci/rpmlint.toml), ksvalidator on the kickstart for this Fedora
# release, actionlint on the workflows, the security controls catalog
# (scripts/ci/security-controls-check.sh, docs/security/), the renewal
# Worker (obpkg/renew-worker: its embedded key matches the release key,
# and its offline tests, which need node and npm; skipped without them
# except in CI).
source "$(dirname "$0")/../lib.sh"

# actionlint, pinned by version and SHA-256 of the release archive.
ACTIONLINT_VERSION=1.7.12
ACTIONLINT_SHA256=8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8

if [[ "${1:-}" == --container ]]; then
  log "running the checks in $FEDORA_IMAGE"
  # The AppStream test renders an SVG icon; Fedora's image loaders (glycin)
  # run each load in a bwrap sandbox, which needs user namespaces. A host
  # that restricts them through AppArmor (Ubuntu 24.04) refuses that to the
  # container, and compose then fails with file-read-error. On GitHub's
  # throwaway runners, which do, this container may make its own namespaces.
  # Never on a person's machine: rootful, with CAP_SYS_ADMIN and unconfined,
  # it would be close to root there. Fedora hosts need nothing.
  sandbox=()
  if [[ "$(cat /proc/sys/kernel/apparmor_restrict_unprivileged_userns 2>/dev/null)" == 1 ]]; then
    if [[ "${GITHUB_ACTIONS:-}" == true ]]; then
      sandbox=(--cap-add SYS_ADMIN --security-opt apparmor=unconfined --security-opt seccomp=unconfined)
      log "GitHub runner that restricts user namespaces: the check container may create its own (image loader sandbox)"
    else
      log "this host restricts user namespaces: the AppStream catalog test will fail here (image loader sandbox)"
    fi
  fi
  in_fedora "${sandbox[@]}" -v "$REPO_ROOT:/src:ro" -w /src \
    -e FEDORA_RELEASE="$FEDORA_RELEASE" -e ACTIONLINT_VERSION="$ACTIONLINT_VERSION" -e ACTIONLINT_SHA256="$ACTIONLINT_SHA256" \
    -e CI="${CI:-}" \
    "$FEDORA_IMAGE" bash -euc '
      dnf -q -y install make ShellCheck rpmlint pykickstart python3 python3-pyyaml tar gzip git zsh fish openssl libxml2 awscli2 bc createrepo_c gnupg2 util-linux-core \
        appstream-compose cpio rpm-build nodejs npm >/dev/null 2>&1 ||
        { echo "dnf install failed" >&2; exit 1; }
      tmp=$(mktemp -d)
      url="https://github.com/rhysd/actionlint/releases/download/v${ACTIONLINT_VERSION}/actionlint_${ACTIONLINT_VERSION}_linux_amd64.tar.gz"
      if curl -fsSL --retry 5 --retry-all-errors --retry-delay 5 -o "$tmp/a.tgz" "$url" && echo "$ACTIONLINT_SHA256  $tmp/a.tgz" | sha256sum -c --quiet -; then
        tar -xzf "$tmp/a.tgz" -C /usr/local/bin actionlint
      else
        echo "actionlint download or checksum failed" >&2; exit 1
      fi
      # The tree is mounted read-only: work on a copy so make lint can clean up.
      cp -a /src /tmp/src && cd /tmp/src && scripts/ci/lint.sh'
  exit $?
fi

cd "$REPO_ROOT" || die "cannot enter $REPO_ROOT"
fail=0
step() { printf '\n--- %s\n' "$*" >&2; }

step "make lint (syntax, ShellCheck, ksvalidator)"
make --no-print-directory lint || fail=1

step "ShellCheck: CI, release and dev-repo scripts, assistant and model service scripts, their lab scripts"
shellcheck -x -S warning scripts/ci/*.sh packages/basalt-assistant/build.sh scripts/lab/assistant-*.sh scripts/lab/eval-capture.sh \
  packages/basalt-agent/build.sh scripts/lab/agent-test.sh packages/basalt-agent/tests/normal.sh packages/basalt-agent/tests/attacks.sh packages/basalt-agent/tests/driver.sh \
  packages/basalt-agent/tests/credwork.sh packages/basalt-agent/tests/credattacks.sh \
  packages/basalt-resolver/build.sh packages/basalt-ledger/build.sh scripts/lab/ledger-test.sh packages/basalt-ledger/tests/*.sh \
  packages/basalt-gate/build.sh scripts/lab/gate-test.sh packages/basalt-gate/tests/*.sh \
  packages/basalt-llm/build.sh packages/basalt-llm/basalt-llm-start packages/basalt-llm/basalt-llm-fetch \
  packages/basalt-llm/basalt-llm-select packages/basalt-llm/tests/select-test.sh scripts/data-package.sh scripts/release/*.sh scripts/dev/*.sh \
  packages/cotty/*.sh packages/cotty/deb/*.postinst packages/cotty/deb/*.prerm packages/cotty/deb/*.postrm || fail=1

step "Security controls catalog: IDs, implementation paths, verifications, audit guide, generated controls.md"
scripts/ci/security-controls-check.sh || fail=1

step "Shared egress allowlist format: basalt-agent and basalt-resolver carry the same parser"
for f in allowlist.go allowlist_test.go; do
  cmp -s "packages/basalt-agent/internal/allowlist/$f" "packages/basalt-resolver/internal/allowlist/$f" ||
    { echo "packages/basalt-resolver/internal/allowlist/$f differs from basalt-agent's copy" >&2; fail=1; }
done

step "Approval gate client: the copies in basalt-assistant and basalt-agent match pkg/gate"
for m in basalt-assistant basalt-agent; do
  [ -d "packages/$m/internal/gateclient" ] || continue
  for f in canon.go client.go digest.go protocol.go; do
    sed 's/^package gate$/package gateclient/' "packages/basalt-gate/pkg/gate/$f" |
      cmp -s - "packages/$m/internal/gateclient/$f" ||
      { echo "packages/$m/internal/gateclient/$f differs from packages/basalt-gate/pkg/gate/$f" >&2; fail=1; }
  done
done

step "basalt-prompt: ShellCheck and tests (bash, and zsh and fish when installed)"
LC_ALL=C.UTF-8 shellcheck -x -S warning packages/basalt-prompt/basalt-prompt.bash packages/basalt-prompt/basalt-prompt.sh \
  packages/basalt-prompt/basalt-prompt packages/basalt-prompt/tests/prompt-test.sh || fail=1
bash -n packages/basalt-prompt/basalt-prompt.bash || fail=1
if command -v zsh >/dev/null; then zsh -n packages/basalt-prompt/basalt-prompt.zsh || fail=1; fi
if command -v fish >/dev/null; then fish --no-execute packages/basalt-prompt/basalt-prompt.fish || fail=1; fi
LC_ALL=C.UTF-8 packages/basalt-prompt/tests/prompt-test.sh || fail=1

step "basalt-llm: model selection tests"
packages/basalt-llm/tests/select-test.sh || fail=1

step "Release upload: ShellCheck, upload.sh against a local fake S3 endpoint (skipped without the AWS CLI)"
shellcheck -x -S warning scripts/release/tests/upload-test.sh || fail=1

step "Repository metadata expiry: the published-side check, and dnf refusing an expired repomd.xml signature"
shellcheck -x -S warning scripts/release/tests/metadata-expiry-test.sh || fail=1
scripts/release/tests/metadata-expiry-test.sh || fail=1
python3 -m py_compile scripts/release/tests/fake-s3.py && rm -rf scripts/release/tests/__pycache__ || fail=1
scripts/release/tests/upload-test.sh || fail=1

step "Image release: signed SHA256SUMS (throwaway keys), verify-iso.sh, the image upload against the fake S3 endpoint"
shellcheck -x -S warning scripts/release/tests/iso-release-test.sh || fail=1
scripts/release/tests/iso-release-test.sh || fail=1

step "Release checks: promotion list versions (closure --expect), promote.sh, the basalt-release stage in sign.sh"
shellcheck -x -S warning scripts/release/tests/closure-expect-test.sh scripts/release/tests/promote-test.sh \
  scripts/release/tests/sign-stage-test.sh scripts/release/tests/fake-rpm.sh || fail=1
scripts/release/tests/closure-expect-test.sh || fail=1
scripts/release/tests/promote-test.sh || fail=1
scripts/release/tests/sign-stage-test.sh || fail=1

step "Repository metadata renewal: signature schedules, metadata-renew.sh and renewal uploads against a local fake S3 endpoint"
shellcheck -x -S warning scripts/release/tests/metadata-renew-test.sh || fail=1
scripts/release/tests/metadata-renew-test.sh || fail=1

step "Renewal Worker: ShellCheck, the embedded release key, the offline tests (obpkg/renew-worker)"
shellcheck -x -S warning obpkg/renew-worker/embed-key.sh || fail=1
obpkg/renew-worker/embed-key.sh --check || fail=1
if command -v npm >/dev/null; then
  # In a copy, with the runtime dependency only (OpenPGP.js, from the lockfile).
  wtmp="$(mktemp -d)"
  cp -a obpkg/renew-worker/. "$wtmp/"
  rm -rf "$wtmp/node_modules"
  (cd "$wtmp" && npm ci --omit=dev --ignore-scripts --no-audit --no-fund >/dev/null && npm test) || fail=1
  rm -rf "$wtmp"
elif [[ -n "${CI:-}" ]]; then
  echo "npm is not installed, and CI must run the renewal Worker tests" >&2
  fail=1
else
  log "npm not installed, renewal Worker tests not run"
fi

step "AppStream: the metadata of the packages validates, the catalog step builds a catalog dnf reads"
shellcheck -x -S warning scripts/release/tests/appstream-test.sh || fail=1
scripts/release/tests/appstream-test.sh || fail=1

step "basalt-dev (scripts/dev/dev-repo.sh): ShellCheck, version ordering, Release marks, refusals, the lock"
shellcheck -x -S warning scripts/dev/tests/dev-repo-test.sh || fail=1
scripts/dev/tests/dev-repo-test.sh || fail=1

step "basalt-release: ShellCheck, the dnf keys of a session without root, the desktop's serial console and Bluetooth repairs, the kept /home labels"
shellcheck -x -S warning packages/basalt-release/basalt-dnf-user-keys packages/basalt-release/tests/dnf-user-keys-test.sh \
  packages/basalt-release/basalt-serial-console-repair packages/basalt-release/tests/serial-console-repair-test.sh \
  packages/basalt-release/basalt-desktop-bluetooth packages/basalt-release/tests/desktop-bluetooth-test.sh \
  packages/basalt-release/basalt-home-relabel packages/basalt-release/tests/home-relabel-test.sh || fail=1
packages/basalt-release/tests/dnf-user-keys-test.sh || fail=1
packages/basalt-release/tests/serial-console-repair-test.sh || fail=1
packages/basalt-release/tests/desktop-bluetooth-test.sh || fail=1
packages/basalt-release/tests/home-relabel-test.sh || fail=1

step "basalt-snapshots: ShellCheck, basalt-rollback tests (kernels, the switch, relabel, prepared updates, the shutdown check, the dnf hook)"
shellcheck -x -S warning packages/basalt-snapshots/basalt-rollback packages/basalt-snapshots/basalt-rollback-pending \
  packages/basalt-snapshots/tests/rollback-test.sh || fail=1
packages/basalt-snapshots/tests/rollback-test.sh || fail=1

step "basalt-voice: ShellCheck, speech model manifest (pinned, checksummed, public-domain Piper voices only)"
shellcheck -x -S warning packages/basalt-voice/build.sh packages/basalt-voice/basalt-voice-fetch packages/basalt-voice/tests/manifest-test.sh || fail=1
packages/basalt-voice/tests/manifest-test.sh || fail=1

step "basalt-models: ShellCheck, tests (policy decision, requests, downloads against a local HTTPS server)"
shellcheck -x -S warning packages/basalt-models/basalt-models-request packages/basalt-models/basalt-models-request-admin \
  packages/basalt-models/basalt-models-run packages/basalt-models/tests/models-test.sh || fail=1

step "basalt-voice-piper: ShellCheck (the manifest's CC0 voices are checked with basalt-voice above)"
shellcheck -x -S warning packages/basalt-voice-piper/build.sh || fail=1
packages/basalt-models/tests/models-test.sh || fail=1

step "NVIDIA driver (basalt-nonfree): ShellCheck, basalt-nvidia tests (trial, check, fallback, kernel guard)"
shellcheck -x -S warning packages/nvidia/check-identical.sh packages/nvidia/basalt-nvidia/basalt-nvidia \
  packages/nvidia/basalt-nvidia/99-zz-basalt-nvidia.install packages/nvidia/basalt-nvidia/basalt-nvidia-run \
  packages/nvidia/tests/basalt-nvidia-test.sh scripts/lab/nvidia-test.sh scripts/release/nonfree-kernels.sh || fail=1
packages/nvidia/tests/basalt-nvidia-test.sh || fail=1

step "NVIDIA kernel module alert: nonfree-kernel-check.sh against fake signed channels, the issue logic with a stub gh"
shellcheck -x -S warning scripts/release/tests/nonfree-kernel-check-test.sh || fail=1
scripts/release/tests/nonfree-kernel-check-test.sh || fail=1

step "Python syntax: evaluation suite tools, ledger and gate lab fixtures"
python3 -m py_compile eval/tools/*.py && rm -rf eval/tools/__pycache__ || fail=1
python3 -m py_compile packages/basalt-ledger/tests/*.py && rm -rf packages/basalt-ledger/tests/__pycache__ || fail=1
python3 -m py_compile packages/basalt-gate/tests/*.py && rm -rf packages/basalt-gate/tests/__pycache__ || fail=1

step "basalt-gate: registry, hard limits and protocol fixtures are valid JSON; the policy is valid XML"
for f in packages/basalt-gate/actions.d/*.json packages/basalt-gate/hardlimits.json packages/basalt-gate/testdata/protocol/*.json \
  packages/basalt-gate/testdata/registry/*.json; do
  python3 -m json.tool "$f" >/dev/null || { echo "$f: not valid JSON" >&2; fail=1; }
done
xmllint --noout packages/basalt-gate/dist/org.basalt-os.gate.policy || fail=1

step "Python syntax: assistant policy query helper"
python3 -c "import ast, sys; ast.parse(open(sys.argv[1]).read(), sys.argv[1])" packages/basalt-assistant/dist/basalt-policy-query || fail=1

step "ksvalidator: kickstart (F$FEDORA_RELEASE syntax)"
# The %include files are generated by %pre at install time; they are not
# followed here (no -i), only the kickstart itself is validated.
ksvalidator -v "F$FEDORA_RELEASE" kickstart/basalt-server.ks || fail=1

step "rpmlint: package specs"
mapfile -t specs < <(find packages -name '*.spec' -not -path 'packages/lab/*' | sort)
rpmlint -c scripts/ci/rpmlint.toml "${specs[@]}" || fail=1

if command -v actionlint >/dev/null; then
  step "actionlint: workflows"
  actionlint -no-color .github/workflows/*.yml || fail=1
else
  log "actionlint not installed, workflows not checked"
fi

step "basalt-installer: ShellCheck and Python syntax (build, live image, lab test scripts)"
shellcheck -x -S warning packages/basalt-installer/build.sh packages/basalt-installer/live/build-live.sh \
  packages/basalt-installer/live/mkosi.finalize.chroot packages/basalt-installer/live/mkosi.extra/usr/libexec/basalt-installer/ui-select packages/basalt-installer/live/mkosi.extra/usr/libexec/basalt-installer/ui-start \
  packages/basalt-installer/live/mkosi.extra/usr/libexec/basalt-installer/gui-session \
  packages/basalt-installer/tests/*.sh packages/basalt-installer/live/tests/*.sh \
  packages/basalt-installer/live/desktop/mkosi.extra/usr/libexec/basalt-live/finalize-desktop || fail=1
packages/basalt-installer/tests/gui-display-test.sh || fail=1
packages/basalt-installer/live/tests/release-gate-test.sh || fail=1
python3 -m py_compile packages/basalt-installer/tests/*.py && rm -rf packages/basalt-installer/tests/__pycache__ || fail=1

[[ $fail == 0 ]] || die "lint failed"
log "all checks passed"
