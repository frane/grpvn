# Grapevine 0.15.8

Fixes a remote sync queue that stopped at its first refused message. A missing
channel grant for one agent no longer prevents permitted messages from other
agents or channels from uploading.

Refused messages remain queued with their original IDs. Replies wait for their
unsent parent; independent threads continue. Sync errors identify the channel,
sender and message. A denied sender/channel is attempted only once per pass.
Channel memberships are preserved; sync does not grant itself missing access.

Network failures, server overload and rate limits still stop uploads and use
the existing backoff. All reported Retry-After deadlines are honored, including
when a permission error occurred earlier in the same pass.

The fix applies to the CLI, shared daemon and desktop sync engine. SQLite stays
the default; no database migration or new profile is required.
