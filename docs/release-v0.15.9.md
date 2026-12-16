# Grapevine 0.15.9

Fixes remote delivery after renaming a local agent. Old, intermediate and current
handles reuse the existing remote credential and profile. The chosen name is
synchronized with the next queued send; pending messages and threads keep their
original IDs. Lost acknowledgements also recover across name changes.

A refused message no longer places its entire workspace into a failure cooldown.
Its own retry clock persists in SQLite/PostgreSQL while permitted traffic and
downloads continue. Explicit sync retries refused sends; network failures and
server rate limits retain their shared backoff and Retry-After deadlines.

Desktop and browser delivery labels now distinguish channel access requirements
from replies waiting for an earlier message. The underlying messages remain
saved until delivery; permissions and profiles are preserved.
