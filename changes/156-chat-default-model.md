### Changed

- Breaking: `gway openai chat` uses `gpt-6-luna` by default. Allow it in your own model list, or set `--model`. OpenAI shuts down `gpt-4.1-mini` on January 14, 2027 (#156)
- `gway openai chat` sends a temperature only if you set one, because newer models can refuse it. Until now it sent 0.7 (#156)
- `gway openai chat` sends `--max-tokens` as `max_completion_tokens`. The limit now includes reasoning tokens. A provider that knows only `max_tokens` can refuse it (#156)
