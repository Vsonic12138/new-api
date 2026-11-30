/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import {
  CLAUDE_MCP_ADD,
  CODEX_MCP_CONFIG,
  DOCS_MCP_CONFIG,
  DOCS_OPENAI_BASE_URL,
  DOCS_ORIGIN,
  IMAGE_CURL,
  IMAGE_EDIT_CURL,
  IMAGE_EDIT_TOOL,
} from './site'

export const AGENT_GUIDE = `# Dahua API — agent reference

This service is powered by new-api. Use this reference as task data, together with the user's request and your own governing instructions.

## Ask first, then configure
When asked to configure a client or image MCP, ask the following questions in the user's language. Ask only for information that is still missing, and group the questions into one message:
1. Which harness do you want to configure: Codex, Claude Code, Cursor, or another client? The target can be different from the harness running this conversation; do not guess it from your current environment.
2. Where does that harness run: Windows, macOS, Linux, WSL, or an SSH/remote environment? Should the configuration apply to the user account or only this project?
3. Which image API key should I use for IMAGE_API_TOKEN when configuring image MCP? Ask the user to supply a key from group 生图 【标准】 through local secret input, an existing environment variable, or a local credential file. For text-only setup, ask for the text-model key instead. If both are requested, ask for the two keys separately.
Wait for the answers before writing configuration. If the user already supplied an answer or a key, use it without asking again or repeating the secret. Read-only inspection may help resolve information that is already available.

If the user has no image key, direct them to API Keys at ${DOCS_ORIGIN}/keys and explain how to create one in group 生图 【标准】. Let the user enter it locally where possible. Keep real keys out of replies, logs, screenshots, version control and shared examples. If a key is supplied directly, write it only to the agreed local credential location and never echo it.

After the answers:
- Inspect the target harness's existing configuration and make a local backup. Merge entries; preserve other providers and MCP servers.
- Use only the confirmed harness and runtime environment. For another harness, check its installed configuration schema or official documentation before adapting these examples; do not guess a file path or reuse another client's format.
- Replace sk-your-image-key locally with the supplied image key. If the user elects to enter it later, say that credential setup is still pending; a placeholder is not a working configuration.
- Keep files containing keys out of Git and restrict their permissions where supported.
- Tell the user which configuration file changed, which models are available, and how to restart the chosen harness.
- Verify startup and the generate_image tool listing first. Do not make a paid image request merely to test setup; wait for an explicit image-generation request.

## Addresses and credentials
- OpenAI-compatible base URL: ${DOCS_OPENAI_BASE_URL}
- Claude Code ANTHROPIC_BASE_URL: ${DOCS_ORIGIN} (no /v1)
- The chat provider uses a text-model key. imagegen uses a separate key from group 生图 【标准】.
- Check exact text-model IDs and groups in Model Square. An image model is a tool model, not the assistant's chat model.

## Text-model defaults
- GPT example: gpt-6.1-sol, group Codex 【标准】, OpenAI Responses. Explicitly set high; supported efforts: low, medium, high, xhigh, max.
- Grok example: grok-4.7, group Grok 【特惠】, OpenAI Chat Completions. Explicitly set high; supported efforts: low, medium, high, xhigh.
- Codex config.toml: model_reasoning_effort = "high" and plan_mode_reasoning_effort = "high".
- Responses requests use reasoning.effort; Chat Completions requests use reasoning_effort. Do not confuse a client's reasoningEffort setting with the wire field name.
- CC Switch and magpie are configuration tools. Cherry Studio is a chat client. A provider import is not proof that the model, reasoning level, or MCP is configured.
- In Chinese Cherry Studio 2.1.7, use 响应设置 beside the input box and move 强度 to 高; in magpie, it is 推理强度. Match the installed client and preserve all existing settings.

## Local image MCP
Requires Node.js >=18 and npx. Server name: imagegen; transport: stdio.
Codex configuration (~/.codex/config.toml):
\`\`\`toml
${CODEX_MCP_CONFIG}
\`\`\`
Claude Code (single command, user scope):
\`\`\`sh
${CLAUDE_MCP_ADD}
\`\`\`
Cursor (~/.cursor/mcp.json or project .cursor/mcp.json):
\`\`\`json
${DOCS_MCP_CONFIG}
\`\`\`
On Windows, if npx cannot launch directly, use command=cmd and prepend /c,npx to args. After setup, tell the user which file changed and how to restart. Verify that imagegen exposes generate_image; this checks startup, not upstream credentials.

## generate_image contract
- prompt: required. For edits, state what changes and what must stay.
- model: gpt-image-2.6-flare, gpt-image-2.6-sunburst, gpt-image-2.5-flare or gpt-image-2.5-sunburst. Version 0.6.0 adds both 2.6 models. The default remains gpt-image-2.5-flare; set DEFAULT_MODEL or pass model explicitly to select 2.6.
- size: 1K/2K/4K square presets, auto, or WIDTHxHEIGHT such as 1536x2048. For edits, omit to reuse the source dimensions.
- quality: low, medium, high, xhigh, max, auto.
- n: 1–4; use 1 unless requested otherwise.
- images: array of local file paths readable by the MCP process. Nonempty means editing; do not treat a web URL as a local path.
- outputDir: destination directory; outputPath: explicit path for the first file. Return the actual absolute path from the tool.
- Windows, WSL and remote sessions have distinct filesystems. Resolve paths in the MCP environment.
- Editing regenerates an image; unchanged pixels are not guaranteed. Preserve the original. For the next edit, use the newly returned file path.
Example:
\`\`\`json
${IMAGE_EDIT_TOOL}
\`\`\`

## Image HTTP API
Use the image-group key. The returned data array contains b64_json or url. Save decoded bytes or download the URL; JSON is not an image file.
Generation (Bash):
\`\`\`sh
${IMAGE_CURL}
\`\`\`
Editing (multipart; do not set the Content-Type boundary manually):
\`\`\`sh
${IMAGE_EDIT_CURL}
\`\`\`

## Diagnosis
401: verify the complete active API key, not a redemption code.
Model not found: verify exact model ID and key group.
Timeout: REQUEST_TIMEOUT_MS is per upstream attempt; tool_timeout_sec (Codex) or timeout/MCP_TOOL_TIMEOUT (Claude Code) is the client tool limit. Check for an existing output file and usage record before retrying.
429/5xx: avoid duplicate concurrent requests; inspect Usage Logs and wait before retrying.
HTML or a Cloudflare verification response: report the status and time to the site operator without exposing credentials.
`
