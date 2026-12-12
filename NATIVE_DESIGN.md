# Native interface design

Token Consume is a Windows desktop control panel for running and observing independent API workload teams. The primary task is to configure a connection, start a session, see which teams are working, and stop without losing received usage.

## Reference material

Read on 2026-12-11:

- https://github.com/pbakaus/impeccable — intentional visual hierarchy, restrained structure, legibility, empty states, and visual critique. Its web detector does not inspect GDI/Win32 rendering; no detector result is claimed.
- https://github.com/anthropics/skills/tree/main/skills/frontend-design — subject-specific typography and layout, plain interface copy, deliberate palette, and screenshot-based review.

The public documents were read as design references. No plugin, global skill, hook, telemetry, or npm dependency was installed.

## Direction

A practical instrument panel: a narrow slate rail contains session status and actual workload limits; the light workspace prioritizes measured tokens, team health and recent activity; a quiet fixed-width connection panel contains the controls. No decorative charts, placeholder navigation, gradients, promotional copy, or repeated metric cards.

## Visual system

- Canvas `#F3F6F8`, surface `#FFFFFF`, rail `#1C303D`.
- Primary text `#1C303D`, secondary text `#526775`, separators `#DCE4E9`.
- Action `#176879`; success `#226A51`; warning `#8A5D17`; error `#A63E3E`.
- Segoe UI for Windows controls and text; Bahnschrift for the large token counter; Consolas for response text.
- Spacing follows 4/8/12/16/24/32 device-independent pixels. Fields have consistent heights; buttons have visible keyboard focus; color is paired with state text.
- Sidebar and form keep their proportions as the center workspace grows. The team and activity panes scroll at the minimum supported window size. A shorter form keeps Start/Stop inside a 430-DIP client height; the secondary rail disappears below 640 DIP.
- State text and validation use a native STATIC control with name-change notifications. Native field labels, tab navigation and button focus remain available alongside the custom GDI presentation.

## Implementation scope

Only the native presentation, layout and interaction feedback change. The Go runner, provider contract and saved credential precedence remain the source of behavior. Start/Stop and native close continue to wait for in-flight requests. UI changes stay in memory, matching the current application.

## Verification

Build with `go build -tags native -trimpath -ldflags "-s -w -H windowsgui"` and run `go test -tags native ./...`. The supplementary native design smoke script uses only a loopback SSE fixture and fake keys, captures screenshots, checks sizing, and verifies drain/persistence. Inspect captures before delivery.

Final validation, 2026-12-12 (Asia/Bangkok):

- `go test -tags native ./...`, `go test ./...` and `go vet -tags native ./...` passed with Go 1.26.3, Windows amd64, CGO disabled.
- Native layout checks passed at 100%, 125%, 150% and 200%, including a 1340×650 client at 150% and a wide, low 2400×860 client at 200%.
- A real native window passed both loopback SSE scenarios: Stop while active and confirm Close while active. Each scenario dispatched exactly five requests, completed four, refused one with HTTP 401, and saved 131,072 input + 164 output = 131,236 tokens, with no unknown usage. The refusing team stopped independently.
- Idle/Preview/model discovery sent no generation requests. Invalid worker input was exposed through the native status control. Settings locked during runs, keys remained password-masked, and response/log tabs switched correctly.
- Screenshots at 1360×900 and 1120×760 were captured from the compiled Windows application and inspected. The interactive desktop was at 96 DPI; higher DPI coverage above is automated layout coverage rather than physical-monitor screenshots. Screen-reader speech itself has not been tested.
- `TokenConsume-Native.exe` and `TokenConsume-Native-Design.exe` have identical SHA-256: `C1AF5FF2133E8B0AF480C37BBCFAAB636869BF358D092D7F415D687042DB483F`.

Evidence is retained under `.test-artifacts/native-design-images/`, with `native-design-report.json` describing both scenarios and paths to their per-team summaries. `native-running-progress.png` shows mixed running/success/error states; its values and keys are fixture data, not account usage. `native-response.png` shows the alternate response pane.

The earlier read-only review identified two Go provider gaps: full `/v1/chat/completions` base URLs were not normalized, and some configuration errors inside HTTP-200 SSE events could be treated as transient. The later CLI maintenance work fixes both with focused regression tests; both the native and browser editions share those provider fixes. Responses API remains the only generation protocol; no Chat Completions conversion was added.
