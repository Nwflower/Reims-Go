import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { test } from "node:test";
import { checkPRModel, missingDeclarations } from "./pr-model.mjs";

const declaration = "model: deepseek/deepseek-R1";
const opened = { action: "opened", pull_request: { number: 42, base: { ref: "main" } } };
const options = { apiUrl: "https://api.example.invalid", repository: "owner/repo", token: "test" };

test("requires visible model and coding tool declarations", () => {
  for (const model of ["deepseek/deepseek-R1", "google/Gemini 4 Neon", "anthropic/Claude 4.5 Sonnet", "none", "None"]) {
    for (const tool of ["tool: Cursor", "tool: Claude Code", "tool: T3 Code", "tool: VS Code", "tool: WorkBuddy", "tool: OpenAI Codex", "agent: WorkBuddy"]) {
      assert.deepEqual(missingDeclarations(`model: ${model}\r\n${tool}`), []);
    }
  }
  assert.deepEqual(missingDeclarations(declaration), ["tool"]);
  assert.deepEqual(missingDeclarations("tool: Cursor"), ["model"]);
  assert.deepEqual(missingDeclarations("model: google/\ntool: Cursor"), ["model"]);
  assert.deepEqual(missingDeclarations("model: /gemini\ntool: Cursor"), ["model"]);
  assert.deepEqual(missingDeclarations("model: gemini\ntool: Cursor"), ["model"]);
  assert.deepEqual(missingDeclarations(`${declaration}\ntool:   `), ["tool"]);
  assert.deepEqual(missingDeclarations(`${declaration}\n<!-- tool: WorkBuddy -->`), ["tool"]);
  assert.deepEqual(missingDeclarations("```\n" + declaration + "\ntool: Cursor\n```"), ["model", "tool"]);
  assert.deepEqual(missingDeclarations(null), ["model", "tool"]);
});

test("rejects template placeholders and unknown values", () => {
  for (const invalidModel of [
    "model: provider/model",
    "model: 提供方/模型名称",
    "model: unknown/unknown",
    "model: google/unknown",
    "model: unknown/GPT-5",
    "model: none/none",
  ]) {
    assert.deepEqual(missingDeclarations(`${invalidModel}\ntool: Cursor`), ["model"], invalidModel);
  }
  for (const invalidTool of [
    "tool: unknown",
    "tool: tool",
    "tool: none",
    "tool: 名称",
    "tool: 工具名称",
    "agent: unknown",
  ]) {
    assert.deepEqual(missingDeclarations(`${declaration}\n${invalidTool}`), ["tool"], invalidTool);
  }
});

test("closes and comments on opened or reopened PRs when declarations are missing", async () => {
  const cases = [
    ["", ["model", "tool"]],
    [declaration, ["tool"]],
    ["tool: VS Code", ["model"]],
    ["model: none\ntool: VS Code", []],
    [`${declaration}\ntool: T3 Code`, []],
    [`${declaration}\nagent: WorkBuddy`, []],
  ];
  for (const action of ["opened", "reopened"]) {
    for (const [body, missing] of cases) {
      const calls = [];
      const request = async (url, init) => {
        calls.push([url, init.method, init.body]);
        return { ok: true, json: async () => ({ state: "open", base: { ref: "main" }, body }) };
      };
      assert.deepEqual(
        await checkPRModel({ ...opened, action }, { ...options, request }),
        missing.length ? { status: "closed", missing } : "accepted",
      );
      assert.equal(calls.length, missing.length ? 3 : 1);
      if (missing.length) {
        assert.equal(calls[1][0], "https://api.example.invalid/repos/owner/repo/issues/42/comments");
        assert.equal(calls[1][1], "POST");
        const payload = JSON.parse(calls[1][2]);
        assert.match(payload.body, /\.github\/PULL_REQUEST_TEMPLATE\.md/);
        assert.match(payload.body, /coding harness/);
        assert.deepEqual(calls[2], [
          "https://api.example.invalid/repos/owner/repo/pulls/42",
          "PATCH",
          JSON.stringify({ state: "closed" }),
        ]);
      }
    }
  }
});

test("does not silently close PR if posting guidance comment fails", async () => {
  const calls = [];
  const request = async (url, init) => {
    calls.push([url, init.method]);
    if (init.method === "POST") return { ok: false, status: 503 };
    return { ok: true, json: async () => ({ state: "open", base: { ref: "main" }, body: "" }) };
  };
  await assert.rejects(
    checkPRModel(opened, { ...options, request }),
    /Could not comment on PR #42 \(HTTP 503\)/,
  );
  assert.deepEqual(calls, [
    ["https://api.example.invalid/repos/owner/repo/pulls/42", undefined],
    ["https://api.example.invalid/repos/owner/repo/issues/42/comments", "POST"],
  ]);
});

test("unedited PR template does not satisfy declarations", async () => {
  const template = await readFile(new URL("../../.github/PULL_REQUEST_TEMPLATE.md", import.meta.url), "utf8");
  assert.deepEqual(missingDeclarations(template), ["model", "tool"]);
});

test("skips existing PR updates and other base branches", async () => {
  const request = () => assert.fail("The API must not be called");
  for (const action of ["edited", "synchronize", "ready_for_review"]) {
    assert.equal(await checkPRModel({ ...opened, action }, { ...options, request }), "skipped");
  }
  const otherBase = { ...opened, pull_request: { ...opened.pull_request, base: { ref: "release" } } };
  assert.equal(await checkPRModel(otherBase, { ...options, request }), "skipped");
});
