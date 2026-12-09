#!/usr/bin/env bash
# Stop hook: after every assistant turn, regenerate the Markdown transcript of the current
# session under ai/transcripts/. Only the visible conversation is written: user prompts,
# assistant text, tool calls and tool results. Model reasoning blocks are not part of the chat
# and are skipped. Harness-injected <system-reminder> blocks are stripped because they carry
# local context (e.g. account details), not conversation.
set -euo pipefail

readonly TRANSCRIPTS_DIR_NAME="ai/transcripts"
readonly SESSION_ID_PREFIX_LEN=8
readonly TOOL_RESULT_MAX_CHARS=1500

hook_input="$(cat)"
transcript_path="$(jq -r '.transcript_path // empty' <<<"$hook_input")"
session_id="$(jq -r '.session_id // empty' <<<"$hook_input")"
project_dir="${CLAUDE_PROJECT_DIR:-$(jq -r '.cwd // empty' <<<"$hook_input")}"

if [[ -z "$transcript_path" || ! -f "$transcript_path" || -z "$project_dir" ]]; then
  exit 0
fi

out_dir="$project_dir/$TRANSCRIPTS_DIR_NAME"
mkdir -p "$out_dir"

first_ts="$(jq -nr 'first(inputs | select(.timestamp != null) | .timestamp) // empty' "$transcript_path")"
session_date="${first_ts%%T*}"
out_file="$out_dir/${session_date:-undated}-session-${session_id:0:SESSION_ID_PREFIX_LEN}.md"

jq -r --argjson max "$TOOL_RESULT_MAX_CHARS" '
  def strip_reminders: gsub("<system-reminder>[\\s\\S]*?</system-reminder>"; "") | sub("^\\s+"; "") | sub("\\s+$"; "");
  def clip: if length > $max then .[0:$max] + "\n… [truncated]" else . end;
  def result_text:
    if type == "string" then .
    elif type == "array" then [ .[] | select(.type == "text") | .text ] | join("\n")
    else tostring end;

  select((.type == "user" or .type == "assistant") and (.isMeta != true) and (.isSidechain != true))
  | . as $entry
  | if .type == "user" then
      if (.message.content | type) == "string" then
        (.message.content | strip_reminders) as $t
        | if $t == "" then empty else "## ❯ User\n\n" + $t + "\n" end
      else
        .message.content[]
        | if .type == "text" then
            (.text | strip_reminders) as $t
            | if $t == "" then empty else "## ❯ User\n\n" + $t + "\n" end
          elif .type == "tool_result" then
            (.content | result_text | strip_reminders | clip) as $t
            | "  ⎿ Tool result:\n\n```text\n" + $t + "\n```\n"
          else empty end
      end
    else
      .message.content[]?
      | if .type == "text" then "## ⏺ Claude\n\n" + .text + "\n"
        elif .type == "tool_use" then
          "⏺ **" + .name + "**\n\n```json\n" + (.input | tojson | clip) + "\n```\n"
        else empty end
    end
' "$transcript_path" > "$out_file.tmp"

{
  echo "# Session ${session_id} (${session_date:-undated})"
  echo
  echo "_Auto-exported by .claude/hooks/export-transcript.sh after every turn. Unedited._"
  echo
  cat "$out_file.tmp"
} > "$out_file"
rm -f "$out_file.tmp"
