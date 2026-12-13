const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

vm.runInThisContext(fs.readFileSync(path.join(__dirname, "mas-brand.js"), "utf8"), {
  filename: "mas-brand.js",
});
const api = globalThis.__atriumMasBrand;
assert.ok(api, "script must expose __atriumMasBrand");

test("mapping version and visible terms", () => {
  assert.equal(api.version, "2026-12-13-mas-1.31.0");
  assert.equal(api.rewrite("Matrix Authentication Service"), "Atrium");
  assert.equal(api.rewrite("Matrix ID"), "组织账号");
  assert.equal(api.rewrite("Matrix"), "Atrium");
  assert.equal(api.rewrite("homeserver administrator"), "服务地址 administrator");
  assert.equal(api.rewrite("Home server"), "服务地址");
});

test("protocol surfaces are left intact", () => {
  assert.equal(api.rewrite("Matrix.org"), "Matrix.org");
  assert.equal(api.rewrite("matrix.example.com"), "matrix.example.com");
  assert.equal(api.rewrite("@alice:matrix.example.com"), "@alice:matrix.example.com");
  assert.equal(api.opaque("https://matrix.example.com/Matrix"), true);
  assert.equal(api.opaque("/_matrix/client/versions"), true);
  assert.equal(api.rewrite("matrix.example.com"), "matrix.example.com");
});
