# OpenDesign Cloud catalogue snapshot

`models.json` and `prices.json` are the responses the OpenDesign official client
reads for the opendesign provider:

- `models.json`: `GET https://amr-link.open-design.ai/v1/models` with
  `Authorization: Bearer $OPENDESIGN_API_KEY` (the `@ai-sdk/openai-compatible`
  model list OpenCode is configured with).
- `prices.json`: `GET https://amr-api.open-design.ai/api/v1/public/model-prices`.

Regenerate both snapshots from the live API when the provider is updated:

```sh
curl -fsS -H "Authorization: Bearer $OPENDESIGN_API_KEY" \
  https://amr-link.open-design.ai/v1/models -o models.json
curl -fsS https://amr-api.open-design.ai/api/v1/public/model-prices \
  -o prices.json
```

`TestOpenDesignCatalog` checks the compiled-in catalogue against these files, and
`TestOpenDesignModelsFetchFromCloud` checks the runtime refresh parser against
`models.json`.
