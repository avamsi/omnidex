```
$ go run github.com/avamsi/omnidex@latest
```

In `~/.codex/config.toml`:

```toml
model_provider = "omnidex"

[model_providers.omnidex]
name = "omnidex"
base_url = "http://127.0.0.1:6664"
requires_openai_auth = true
supports_websockets = true
model_catalog_url = "http://127.0.0.1:6664/models"

[model_providers.omnidex.capabilities]
remote_compaction = "v2"
```
