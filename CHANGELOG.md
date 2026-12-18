# Changelog

## [v0.0.2](https://github.com/mashiike/katabira/compare/v0.0.1...v0.0.2) - 2026-12-18

- Support Vertex AI with ADC in the Gemini provider by @mashiike in https://github.com/mashiike/katabira/pull/13
- Add gcp_secret for MCP settings and shell nodes by @mashiike in https://github.com/mashiike/katabira/pull/15
- refactor: make async webhook run submission replaceable by @mashiike in https://github.com/mashiike/katabira/pull/16
- feat: run async webhook runs through Cloud Tasks by @mashiike in https://github.com/mashiike/katabira/pull/22
- chore: upgrade all Go dependencies by @mashiike in https://github.com/mashiike/katabira/pull/23
- docs: reorganize project documentation by @mashiike in https://github.com/mashiike/katabira/pull/24
- Keep run records in object storage with run.store by @mashiike in https://github.com/mashiike/katabira/pull/26
- feat: run async webhook runs through Amazon SQS by @mashiike in https://github.com/mashiike/katabira/pull/25
- Accept a local directory in run.store by @mashiike in https://github.com/mashiike/katabira/pull/27
- docs: add documentation maintenance skills by @mashiike in https://github.com/mashiike/katabira/pull/29
- Do not acknowledge queued runs before saving their final status by @mashiike in https://github.com/mashiike/katabira/pull/28

## [v0.0.1](https://github.com/mashiike/katabira/commits/v0.0.1) - 2026-12-11

- build(deps): Bump actions/setup-go from 6.5.0 to 7.1.0 by @dependabot[bot] in https://github.com/mashiike/katabira/pull/5
- build(deps): Bump goreleaser/goreleaser-action from 7.2.3 to 7.3.0 by @dependabot[bot] in https://github.com/mashiike/katabira/pull/4
- build(deps): Bump Songmu/tagpr from 1.20.0 to 1.22.0 by @dependabot[bot] in https://github.com/mashiike/katabira/pull/2
- build(deps): Bump actions/checkout from 7.0.0 to 7.0.1 by @dependabot[bot] in https://github.com/mashiike/katabira/pull/3
- build(deps): Bump the aws-sdk-go group with 4 updates by @dependabot[bot] in https://github.com/mashiike/katabira/pull/7
- build(deps): Bump github.com/go-jose/go-jose/v4 from 4.1.4 to 4.1.9 by @dependabot[bot] in https://github.com/mashiike/katabira/pull/11
- build(deps): Bump github.com/anthropics/anthropic-sdk-go from 1.81.0 to 1.84.0 by @dependabot[bot] in https://github.com/mashiike/katabira/pull/10
- build(deps): Bump github.com/openai/openai-go/v3 from 3.82.0 to 3.111.0 by @dependabot[bot] in https://github.com/mashiike/katabira/pull/9
- build(deps): Bump mvdan.cc/sh/v3 from 3.14.1 to 3.15.0 by @dependabot[bot] in https://github.com/mashiike/katabira/pull/8
- feat: support scoped MCP servers and SSM values by @mashiike in https://github.com/mashiike/katabira/pull/12
