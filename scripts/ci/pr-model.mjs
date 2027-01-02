import { readFile } from "node:fs/promises";
import { pathToFileURL } from "node:url";

const HUMAN_MODEL_RE = /^ {0,3}model:[ \t]+none$/i;
const MODEL_PREFIX_RE = /^ {0,3}model:[ \t]+(.+)$/i;
const MODEL_ITEM_RE = /^([\p{L}\p{N}][\p{L}\p{N}_.+() -]*)\/([\p{L}\p{N}][\p{L}\p{N}_.+() -]*)$/u;
const TOOL_LINE_RE = /^ {0,3}(?:tool|agent):[ \t]+([\p{L}\p{N}][\p{L}\p{N}_.+() /-]*)$/u;
const CHECKED_ACTIONS = new Set(["opened", "reopened"]);

const MODEL_PLACEHOLDERS = new Set([
  "provider", "vendor", "org", "model", "model name",
  "unknown", "n/a", "na", "none", "null", "nil", "tbd", "todo", "xxx",
  "提供方", "模型名称", "未知", "无",
]);

const TOOL_PLACEHOLDERS = new Set([
  "tool", "agent", "name", "tool name", "harness", "ide", "editor",
  "unknown", "n/a", "na", "none", "null", "nil", "tbd", "todo", "xxx",
  "名称", "工具名称", "未知", "无",
]);

function normalizeToken(value) {
  return value.trim().toLowerCase().replace(/[\s_-]+/g, " ");
}

function isValidModelLine(line) {
  if (HUMAN_MODEL_RE.test(line)) return true;
  const prefix = MODEL_PREFIX_RE.exec(line);
  if (!prefix) return false;
  const items = prefix[1].split(",").map((item) => item.trim());
  if (!items.length) return false;
  return items.every((item) => {
    const match = MODEL_ITEM_RE.exec(item);
    if (!match) return false;
    return !MODEL_PLACEHOLDERS.has(normalizeToken(match[1])) && !MODEL_PLACEHOLDERS.has(normalizeToken(match[2]));
  });
}

function isValidToolLine(line) {
  const match = TOOL_LINE_RE.exec(line);
  if (!match) return false;
  return !TOOL_PLACEHOLDERS.has(normalizeToken(match[1]));
}

function buildReminderComment(missing) {
  return [
    `此 PR 暂未检测到完整的开发环境声明（缺失：\`${missing.join("`, `")}\`），此提醒不会自动关闭 PR 或阻断合并。`,
    "",
    "该声明不用于收集或评判底层模型，仅用于确认提交来自人类开发环境或具备上下文感知的 coding harness。",
    "方便时请参照 `.github/PULL_REQUEST_TEMPLATE.md` 在 PR 描述正文补全声明（纯人工编写可填写 `model: none` 与所用编辑器）。",
  ].join("\n");
}

export function missingDeclarations(body) {
  const missing = new Set(["model", "tool"]);
  if (typeof body !== "string") return [...missing];
  let fence = null;
  for (const line of body.replace(/<!--[^]*?(?:-->|$)/g, "").split(/\r?\n/)) {
    const delimiter = /^ {0,3}(`{3,}|~{3,})(.*)$/.exec(line);
    if (fence) {
      if (delimiter && delimiter[1][0] === fence[0] && delimiter[1].length >= fence.length && !delimiter[2].trim()) fence = null;
    } else if (delimiter) {
      fence = delimiter[1];
    } else {
      const trimmed = line.trimEnd();
      if (isValidModelLine(trimmed)) {
        missing.delete("model");
      } else if (isValidToolLine(trimmed)) {
        missing.delete("tool");
      }
    }
    if (missing.size === 0) break;
  }
  return [...missing];
}

export async function checkPRModel(event, { apiUrl, repository, token, request = fetch }) {
  if (!CHECKED_ACTIONS.has(event.action) || event.pull_request?.base?.ref !== "main") return "skipped";
  const number = event.pull_request.number;
  if (!Number.isSafeInteger(number) || number < 1) throw new Error("Invalid pull request number");
  const pullUrl = `${apiUrl}/repos/${repository}/pulls/${number}`;
  const commentsUrl = `${apiUrl}/repos/${repository}/issues/${number}/comments`;
  const headers = {
    Authorization: `Bearer ${token}`,
    Accept: "application/vnd.github+json",
    "Content-Type": "application/json",
  };
  const read = await request(pullUrl, { headers, redirect: "error" });
  if (!read.ok) throw new Error(`Could not read PR #${number} (HTTP ${read.status})`);
  const current = await read.json();
  if (current.state !== "open" || current.base?.ref !== "main") return "skipped";
  const missing = missingDeclarations(current.body);
  if (!missing.length) return "accepted";
  const comment = await request(commentsUrl, {
    method: "POST", headers, redirect: "error", body: JSON.stringify({ body: buildReminderComment(missing) }),
  });
  if (!comment.ok) throw new Error(`Could not comment on PR #${number} (HTTP ${comment.status})`);
  return { status: "warned", missing };
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const event = JSON.parse(await readFile(process.env.GITHUB_EVENT_PATH, "utf8"));
  const result = await checkPRModel(event, {
    apiUrl: process.env.GITHUB_API_URL,
    repository: process.env.GITHUB_REPOSITORY,
    token: process.env.GITHUB_TOKEN,
  });
  if (result.status === "warned") {
    console.warn(`::warning::PR description is missing ${result.missing.join(" and ")}. Follow .github/PULL_REQUEST_TEMPLATE.md to declare your coding environment (for example: model: anthropic/Claude Sonnet or model: none, and tool: Claude Code or tool: VS Code).`);
  }
}
