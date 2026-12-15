# 006 — Native OMP review outcome

`prepareReview` checks the advertised command and `reviewInput` answers the initial turn's target dialogs. OMP 19.5.1 (inspected 2026-12-16) labels bundled commands and user overrides alike as `custom`. The description and menu labels help detect incompatible versions or overrides. They cannot authenticate a command. A changed menu fails the review instead of guessing a numbered option.

A cancelled picker or an empty diff can produce a successful RPC response with no agent run. Preserve OMP's warning on that path. Only publish `review` after the turn settles with an assistant reply. The worker stays available for follow-ups and timeout recovery.

## Evidence

An isolated OMP 19.5.1 sent all four generated review prompts to a local test provider. The commit case used a tag outside the 20 recent commits. A delayed reply was collectible through `wait`. The provider returned scripted text, so this checked target selection and delivery, not model behavior or reviewer quality.

Enabling RPC dialogs also enables widget updates. Replying to a shutdown widget after stdin closed made all four initial archive attempts fail. Restricting replies to dialogs fixed all four. The synthetic RPC fixture in `test_omp_review_targets_and_followup` also sends a shutdown widget and a permission request disguised as the target menu.
