/**
 * pr-review-findings.mjs — pure diff selection, OCR envelope parsing,
 * evidence filtering, inline anchoring, and review summary formatting.
 */

const MAX_FILE_LENGTH = 36_000;
const MAX_INLINE_FINDINGS = 6;
const MAX_PREVIOUS_COMMENTS = 8;
const MARKER_PREFIX = "<!-- reims-pr-review ";
const HUNK = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/;
const SHA = /^[0-9a-f]{40}$/i;
const PROTOCOLS = new Set(["anthropic", "openai", "openai-responses"]);
const SEVERITIES = new Set(["critical", "high", "medium", "low"]);
const SEVERITY_RANK = { critical: 0, high: 1, medium: 2, low: 3 };
const OCR_STATUSES = new Set(["success", "completed_with_warnings", "completed_with_errors", "complete", "partial", "skipped"]);
const DEFAULT_EXCLUDES = [
  "frontend/wailsjs/**",
  "frontend/src/i18n/domains/*.gen.ts",
  "frontend/src/components/*.gen.ts",
  "go.sum",
  "**/package-lock.json",
  "**/pnpm-lock.yaml",
];

export function diffAnchors(patch) {
  const anchors = new Map();
  let left = 0;
  let right = 0;
  for (const row of String(patch ?? "").split("\n")) {
    const hunk = HUNK.exec(row);
    if (hunk) {
      left = Number(hunk[1]);
      right = Number(hunk[2]);
    } else if (row.startsWith("+")) {
      anchors.set("RIGHT:" + right++, { text: row.slice(1), changed: true });
    } else if (row.startsWith("-")) {
      anchors.set("LEFT:" + left++, { text: row.slice(1), changed: true });
    } else if (row.startsWith(" ")) {
      anchors.set("RIGHT:" + right++, { text: row.slice(1), changed: false });
      left++;
    }
  }
  return anchors;
}

export function selectDiffs(files, budget = 45_000) {
  const diffs = [];
  const locations = new Map();
  let partial = 0;
  for (const file of files) {
    const hunks = file.patch?.split(/(?=^@@ -)/m).filter((hunk) => HUNK.test(hunk));
    if (!hunks?.length) continue;
    const diff = { path: file.filename, patch: "" };
    let included = 0;
    for (const hunk of hunks) {
      const candidate = diff.patch + hunk;
      const size = JSON.stringify({ ...diff, patch: candidate }).length;
      if (size <= budget && size <= MAX_FILE_LENGTH) {
        diff.patch = candidate;
        included++;
      }
    }
    if (!diff.patch) continue;
    const anchors = diffAnchors(diff.patch);
    if (!anchors.size) continue;
    diffs.push(diff);
    locations.set(diff.path, anchors);
    budget -= JSON.stringify(diff).length + 1;
    if (included < hunks.length) partial++;
  }
  return { diffs, locations, partial };
}

function globPattern(pattern) {
  let source = "^";
  for (let index = 0; index < pattern.length; index++) {
    const char = pattern[index];
    if (char === "*" && pattern[index + 1] === "*") {
      index++;
      if (pattern[index + 1] === "/") {
        index++;
        source += "(?:.*/)?";
      } else {
        source += ".*";
      }
    } else if (char === "*") {
      source += "[^/]*";
    } else {
      source += /[\^$+.()|{}[\]]/.test(char) ? "\\" + char : char;
    }
  }
  return new RegExp(source + "$");
}

export function isExcludedPath(path, patterns = DEFAULT_EXCLUDES) {
  return patterns.some((pattern) => globPattern(pattern).test(path));
}

export function effectiveDiffStats(numstat, patterns = DEFAULT_EXCLUDES) {
  let files = 0;
  let lines = 0;
  for (const record of numstat.split("\0")) {
    if (!record) continue;
    const [added, deleted, path] = record.split("\t");
    if (!path || isExcludedPath(path, patterns)) continue;
    files++;
    if (/^\d+$/.test(added)) lines += Number(added);
    if (/^\d+$/.test(deleted)) lines += Number(deleted);
  }
  return { files, lines };
}

export function reviewProfile({ files, lines }) {
  if (files <= 5 && lines <= 300) return { tier: "small", effort: "low", concurrency: 4, maxTokensBudget: 400_000 };
  if (files <= 20 && lines <= 1500) return { tier: "medium", effort: "medium", concurrency: 4, maxTokensBudget: 1_200_000 };
  return { tier: "large", effort: "medium", concurrency: 6, maxTokensBudget: 3_000_000 };
}

export function normalizeLLMBaseURL(value, protocol) {
  if (!PROTOCOLS.has(protocol)) throw new Error("PR_REVIEW_LLM_PROTOCOL must be anthropic, openai, or openai-responses");
  let url;
  try {
    url = new URL(value);
  } catch {
    throw new Error("PR_REVIEW_LLM_BASE_URL must be an HTTPS API base URL");
  }
  if (url.protocol !== "https:" || url.username || url.password || url.search || url.hash) {
    throw new Error("PR_REVIEW_LLM_BASE_URL must be an HTTPS API base URL without credentials, query, or fragment");
  }
  url.pathname = url.pathname.replace(/\/+$/, "");
  if (protocol === "anthropic") {
    if (url.pathname.endsWith("/v1")) url.pathname += "/messages";
    else if (!url.pathname.endsWith("/v1/messages")) url.pathname += "/v1/messages";
  } else if (protocol === "openai") {
    if (!url.pathname.endsWith("/chat/completions")) url.pathname += "/chat/completions";
  } else if (!url.pathname.endsWith("/responses")) {
    url.pathname += "/responses";
  }
  return url.href;
}

export function parseReviewMarker(body) {
  if (typeof body !== "string" || !body.startsWith(MARKER_PREFIX)) return null;
  const end = body.indexOf(" -->");
  if (end < 0) return null;
  try {
    const marker = JSON.parse(body.slice(MARKER_PREFIX.length, end));
    if (marker.v !== 2 || !SHA.test(marker.head_sha) || !SHA.test(marker.base_sha) || !SHA.test(marker.main_sha)) return null;
    return marker;
  } catch {
    return null;
  }
}

export function reviewMarker(pull, mainSha, incomplete = false) {
  return MARKER_PREFIX + JSON.stringify({ v: 2, head_sha: pull.head.sha, base_sha: pull.base.sha, main_sha: mainSha,
    ...(incomplete ? { incomplete: true } : {}),
  }) + " -->";
}

export function extractPreviousReview(reviews, reviewComments = [], login = "reims-go-ocr[bot]") {
  const latest = reviews.findLast((review) => review.user?.login === login
    && review.state === "COMMENTED" && review.body?.startsWith(MARKER_PREFIX));
  if (!latest) return null;
  const marker = parseReviewMarker(latest.body);
  return {
    commit: latest.commit_id || null,
    incomplete: Boolean(marker?.incomplete),
    headSha: marker?.head_sha ?? null,
    baseSha: marker?.base_sha ?? null,
    summary: shortText(latest.body.replace(/^<!--[^\n]*-->\r?\n?/, "").trim(), 1200),
    inlineFindings: reviewComments.slice(0, MAX_PREVIOUS_COMMENTS).map((comment) => ({
      path: comment.path,
      line: comment.line ?? comment.original_line ?? null,
      body: shortText(comment.body ?? "", 280),
    })),
  };
}

export function shortText(value, limit) {
  const characters = Array.from(value.trim());
  return characters.length > limit ? characters.slice(0, limit - 1).join("") + "…" : characters.join("");
}

export function plainMarkdown(value) {
  return value
    .replace(/[\u0000-\u001f\u007f-\u009f\u202a-\u202e\u2066-\u2069]+/g, " ")
    .replaceAll("@", "＠")
    .replace(/https?:|\bwww\./gi, (match) => match + "\u200b")
    .replace(/[\\`*_~<>&[\]#!|]/g, "\\$&");
}

export function withoutCodeBlocks(value) {
  return value.replace(/^ {0,3}(`{3,}|~{3,})[^\n]*\n[\s\S]*?(?:^ {0,3}\1[ \t]*\r?$|(?![\s\S]))/gm, "").trim();
}

export function parseOCRJSON(output) {
  let decoded;
  try {
    decoded = JSON.parse(output.trim());
  } catch {
    throw new Error("OCR did not return valid JSON (" + output.length + " stdout characters)");
  }
  if (!decoded || Array.isArray(decoded) || typeof decoded !== "object" || !OCR_STATUSES.has(decoded.status)
    || !Array.isArray(decoded.comments) || (decoded.warnings !== undefined && !Array.isArray(decoded.warnings))
    || (decoded.message !== undefined && typeof decoded.message !== "string")
    || (decoded.manifest !== undefined && (!decoded.manifest || typeof decoded.manifest !== "object" || Array.isArray(decoded.manifest)))) {
    throw new Error("OCR returned an invalid review envelope");
  }
  return { ...decoded, warnings: decoded.warnings ?? [] };
}

export function validFinding(finding) {
  return finding && typeof finding.path === "string" && finding.path.length > 0 && !finding.path.startsWith("/")
    && !finding.path.includes("\\") && !finding.path.split("/").includes("..") && !/[\u0000-\u001f]/.test(finding.path)
    && SEVERITIES.has(finding.severity) && typeof finding.content === "string" && withoutCodeBlocks(finding.content);
}

export function reviewEvidence(content) {
  const lines = withoutCodeBlocks(content).split(/\r?\n/).map((line) => line.trim()).filter(Boolean);
  const fields = {};
  for (const line of lines) {
    const match = /^(Trigger|Impact|Evidence|Fix|Question|Decision):\s*(\S.*)$/i.exec(line);
    if (!match) return null;
    const field = match[1].toLowerCase();
    if (Object.hasOwn(fields, field)) return null;
    fields[field] = match[2];
  }
  if (fields.question && fields.decision && Object.keys(fields).length === 2) {
    return { ...fields, text: [fields.question, fields.decision].join(" ") };
  }
  if (fields.trigger && fields.impact && fields.evidence && !fields.question && !fields.decision) {
    return { ...fields, text: [fields.trigger, fields.impact, fields.evidence, fields.fix].filter(Boolean).join(" ") };
  }
  return null;
}

function findingBody(finding, publishSuggestion = false) {
  const category = typeof finding.category === "string" && finding.category.trim() ? " · " + finding.category.trim() : "";
  let body = "**[" + finding.severity.toUpperCase() + plainMarkdown(category) + "]** " + plainMarkdown(shortText(withoutCodeBlocks(finding.content), 1200));
  if (publishSuggestion && typeof finding.suggestion_code === "string" && finding.suggestion_code.trim()
    && finding.suggestion_code.length <= 4000 && !finding.suggestion_code.includes("```") && !/[\u0000-\u0008\u000b\u000c\u000e-\u001f]/.test(finding.suggestion_code)) {
    const suggestion = finding.suggestion_code.replace(/\r\n?/g, "\n").replace(/\n+$/, "");
    body += "\n\n```suggestion\n" + suggestion + "\n```";
  }
  return body;
}

function anchorComment(finding, locations, publishSuggestions) {
  const start = finding.start_line ?? finding.end_line;
  const end = finding.end_line ?? finding.start_line;
  const anchors = locations.get(finding.path);
  if (!Number.isSafeInteger(start) || !Number.isSafeInteger(end) || start < 1 || end < start || !anchors) return null;
  for (let line = start; line <= end; line++) {
    if (!anchors.has("RIGHT:" + line)) return null;
  }
  const comment = { path: finding.path, line: end, side: "RIGHT", body: findingBody(finding, publishSuggestions) };
  if (start !== end) {
    comment.start_line = start;
    comment.start_side = "RIGHT";
  }
  return comment;
}

function summaryFinding(finding) {
  const start = Number.isSafeInteger(finding.start_line) ? finding.start_line : finding.end_line;
  const end = Number.isSafeInteger(finding.end_line) ? finding.end_line : start;
  const range = Number.isSafeInteger(end) ? ":" + start + (end === start ? "" : "-" + end) : "";
  return "- `" + plainMarkdown(finding.path) + "`" + range + " · " + findingBody(finding);
}

export function classifyFindings(findings, locations, { publishSuggestions = false } = {}) {
  const candidates = findings.filter((finding) => validFinding(finding) && finding.severity !== "low"
    && !["style", "documentation"].includes(String(finding.category ?? "").toLowerCase()))
    .sort((a, b) => SEVERITY_RANK[a.severity] - SEVERITY_RANK[b.severity]);
  const comments = [];
  const fallback = [];
  const questions = new Map();
  const seen = new Set();
  let withheld = 0;
  for (const candidate of candidates) {
    const evidence = reviewEvidence(candidate.content);
    if (!evidence) {
      withheld++;
      continue;
    }
    if (evidence.question) {
      questions.set(evidence.question, evidence.text);
      continue;
    }
    const finding = { ...candidate, content: evidence.text };
    const key = JSON.stringify([finding.path, evidence.trigger, evidence.impact]);
    if (seen.has(key)) continue;
    seen.add(key);
    const comment = anchorComment(finding, locations, publishSuggestions);
    if (comment && comments.length < MAX_INLINE_FINDINGS) comments.push(comment);
    else fallback.push(finding);
  }
  return { comments, fallback, total: seen.size, withheld, questions: [...questions.values()].slice(0, 3) };
}

export function inlineComments(findings, locations) {
  return classifyFindings(findings, locations).comments;
}

export function reviewSummary(copy, assessment, { incomplete, total = 0, withheld = 0, questions = [], fallback = [] }) {
  const lines = [];
  lines.push("- **" + copy.coverage + "**　" + (incomplete ? copy.coveragePartial : copy.coverageComplete));
  lines.push("- **" + copy.findings + "**　" + total);
  if (withheld) lines.push("- **" + copy.withheld + "**　" + withheld);
  if (assessment.warnings?.length) lines.push("- **" + copy.warnings + "**　" + assessment.warnings.length);
  if (fallback.length) {
    lines.push("\n**" + copy.unanchored + "**");
    for (const finding of fallback) lines.push(summaryFinding(finding));
  }
  if (questions.length) {
    lines.push("\n**" + copy.questions + "**");
    for (const question of questions) lines.push("- " + plainMarkdown(shortText(question, 500)));
  }
  return lines.join("\n");
}
