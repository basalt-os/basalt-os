// Tests of dist/50-basalt-assistant.rules with a stand-in polkit:
//   node dist/tests/polkit-rules.test.js
// Prints ok or FAIL per case; exits with the number of failures.
"use strict";
const fs = require("fs");
const path = require("path");
const src = fs.readFileSync(path.join(__dirname, "..", "50-basalt-assistant.rules"), "utf8");
let rule = null;
const polkit = { Result: { YES: "yes", NO: "no", AUTH_ADMIN: "auth_admin", NOT_HANDLED: "not_handled" }, addRule: (f) => { rule = f; } };
new Function("polkit", src)(polkit);

function ask(unit, subject) {
  const action = { id: "org.freedesktop.systemd1.manage-units", lookup: (k) => ({ verb: "start", unit })[k] };
  const s = Object.assign({ local: true, active: true, isInGroup: (g) => g === "wheel" }, subject);
  return rule(action, s);
}

let fail = 0;
function check(name, got, want) {
  if (got === want) console.log("ok    " + name);
  else { fail++; console.log("FAIL  " + name + ": got " + got + ", want " + want); }
}

check("keep unit, active local session: an administrator's password", ask("basalt-snapshot-keep.service", {}), "auth_admin");
check("keep unit, not the active session (an agent): refused, no password dialog", ask("basalt-snapshot-keep.service", { active: false }), "no");
check("keep unit, a remote session: refused", ask("basalt-snapshot-keep.service", { local: false }), "no");
check("the space report: no password at the computer", ask("basalt-snapshots-report@space.service", {}), "yes");
check("the list report from a remote session: not handled here", ask("basalt-snapshots-report@list.service", { local: false }), "not_handled");
check("an apply: an administrator's password", ask("basalt-apply@p-abcdef_01234567.service", {}), "auth_admin");
process.exit(fail);
