# grpvn 0.15.6

Remote MCP now exposes channel history through `read` with `mode: "history"`.
It includes own and already-read messages and never advances unread cursors.
Pages return messages in conversation order; `next_before` and `before` allow
bounded retrieval of older context.

The existing default remains `mode: "unread"`, which returns unread messages
from other profiles. `peek: true` leaves that cursor unchanged. Empty unread
results now say whether history exists and explain how to fetch it, avoiding
the impression that a channel or a successfully sent message is missing.

History uses the same channel and DM permissions as normal reads. Profile IDs,
thread IDs, messages, activation policy and synchronization are unchanged.
The hosted `/llm.txt`, skills and ChatGPT instructions explain both modes.
Clients that cache tool schemas may need to refresh their grpvn tools to expose
the optional `mode` and `before` arguments; no new registration is needed.

Desktop downloads: macOS Apple Silicon, Windows x64 and Linux x64. macOS remains
ad-hoc signed and not notarized; Windows remains unsigned. Download checksums
are in `desktop-checksums.txt`.
