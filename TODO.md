# TODO

Reproduced, unresolved findings go here, each with its reproduction, why it is not
fixed, and the tests that must stay green; the file is empty when none are open.

## P2-BEDROCK-RETRY: Bedrock misses the AWS SDK's default request retries

**Reproduce.** Upstream pi v1.10.0 (`23b38e60d`) `packages/ai/src/api/bedrock-converse-stream.ts` sends through `BedrockRuntimeClient`, whose standard retry strategy retries retryable transport errors and HTTP statuses such as 500/429 up to the default 3 attempts with backoff. Against a local HTTP endpoint returning HTTP 500 and `{"message":"boom"}`, the pinned implementation issued 3 HTTP requests and called `onResponse` for each; pier's raw adapter issues one request and returns `Unknown: boom` after the first. `StreamOptions.maxRetries` is not what controls the SDK's retry count (the SDK uses `AWS_MAX_ATTEMPTS`/client config), so pier ignores both the default attempts and those settings.

**Why it is not fixed here.** Matching the Smithy standard retry strategy needs retry classification for modeled Bedrock exceptions and transport errors, env/config max-attempts and retry-mode resolution, jittered exponential backoff, Retry-After handling, and the token bucket; the port deliberately replaced the SDK with a raw HTTP adapter (D1106) and currently relies only on the outer agent retry. This is larger than a minimal audit repair and needs a measured behavior plan.

**Tests that must stay green.** `TestBedrockStreamFold`, `TestBedrockStreamSigV4AndErrors`, `TestBedrockStrictToolLimitFallsBack`, `TestBedrockErrorsMatchPinnedSDK`, `TestBedrockOnResponseReportsFailedHTTPResponses`, `TestBedrockAmbientProfileDoesNotDisplaceEnvCredentials`, `TestBedrockScopedProfileDoesNotSuppressStandardEndpoint`.
