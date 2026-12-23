# Third-party notices

This project is distributed under the MIT License (see `LICENSE`).

## cpa-opendesign-plugin (berry-shake)

The account API request shapes and device-authorization flow in
`internal/plugin/vela.go` and the login persistence ordering in
`internal/plugin/login.go` are adapted from
[`berry-shake/cpa-opendesign-plugin`](https://github.com/berry-shake/cpa-opendesign-plugin)
(`internal/vela/vela.go`, `internal/opendesign/accountlogin.go`), licensed under
the MIT License:

```text
MIT License

Copyright (c) 2026 berry-shake

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## OpenDesign desktop app (behavioral reference)

Quota and billing behavior follows the published OpenDesign desktop app source
([`open-design`](https://github.com/open-design/open-design),
Apache-2.0), in particular `apps/daemon/src/integrations/vela-billing.ts`,
`vela-wallet.ts`, `vela.ts` and `apps/daemon/src/collab/vela-workspace-context.ts`.
No source code from that repository is bundled; only independently written Go
implementations of the observed API contract are included.

## CLIProxyAPI

This plugin is built against the CLIProxyAPI v8 plugin SDK
(`github.com/router-for-me/CLIProxyAPI/v8`), which is licensed under the MIT
License.
