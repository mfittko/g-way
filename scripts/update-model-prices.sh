#!/usr/bin/env bash
# Writes the built-in price list from the newest commit of the price list of LiteLLM.
set -euo pipefail
cd "$(dirname "$0")/.."

TARGET=internal/proxy/model_prices.json
# Each run has its own file. It is beside the target, so that mv is atomic.
OUT="$TARGET.$$.tmp"
FILE=model_prices_and_context_window.json
TMP=$(mktemp -d)
finish() {
    local status=$?
    rm -rf "$TMP" "$OUT"
    if [ "$status" -ne 0 ]; then
        echo "ERROR: ${TARGET} is unchanged. Run the script again, or keep the old file." >&2
    fi
}
trap finish EXIT

# -q ignores the curl configuration of the user.
download() { curl -q -fsSL --max-time 300 -A update-model-prices "$1"; }

# The exact names of the default allowlist. A pattern such as gpt-4o-* needs no price. Without a name, awk fails.
REQUIRED=$(awk '/^ *(#|$)/ { next } /^ *model:/ { list = 1; next } !/^ *- / { list = 0 } list && !/[*]/ { print $2; n++ } END { exit !n }' config/api_providers.yaml)

download "https://api.github.com/repos/BerriAI/litellm/commits?path=${FILE}&per_page=1" > "$TMP/commits.json"
COMMIT=$(jq -er '.[0].sha' "$TMP/commits.json")
DATE=$(jq -er '.[0].commit.committer.date' "$TMP/commits.json")
download "https://raw.githubusercontent.com/BerriAI/litellm/${COMMIT}/${FILE}" > "$TMP/prices.json"
download "https://raw.githubusercontent.com/BerriAI/litellm/${COMMIT}/LICENSE" > "$TMP/LICENSE"

# -e makes jq fail when an empty download gives no output.
jq -er --arg commit "$COMMIT" --arg date "$DATE" --arg required "$REQUIRED" --rawfile license "$TMP/LICENSE" \
    --arg source "https://github.com/BerriAI/litellm/blob/${COMMIT}/${FILE}" '
# US dollars for one token become US dollars for one million tokens. Rounding removes the noise of the multiplication.
def per_million($model):
  if type == "number" and . >= 0 then . * 1e12 | round / 1e6 else error("invalid price for \($model): \(tojson)") end;

[to_entries | sort_by(.key)[]
  | select((.value.litellm_provider | IN("openai", "anthropic"))
      and (.value.mode | IN("chat", "completion", "embedding", "responses"))
      and (.key | startswith("ft:") | not))
  | .key as $model
  | {key, value: (.value
      | {input: .input_cost_per_token, cached_input: .cache_read_input_token_cost,
         cache_write: .cache_creation_input_token_cost, output: .output_cost_per_token}
      | map_values(select(. != null) | per_million($model)))}
  | select(.value | has("input"))] as $models
| (($required | split("\n")) - ($models | map(.key))) as $missing
| if $missing != [] then error("no price for \($missing | join(", "))")
  elif $license == "" then error("the license is empty") else
    "{",
    ({$source, $commit, $date, $license} | to_entries[] | "  \(.key | tojson): \(.value | tojson),"),
    "  \"models\": {",
    ($models | map("    \(.key | tojson): \(.value | tojson)") | join(",\n")),
    "  }",
    "}"
  end' "$TMP/prices.json" > "$OUT"
mv "$OUT" "$TARGET"
