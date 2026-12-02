# grpvn 0.15.1

Desktop workspace sign-out and expired-session recovery now work from the
workspace menu.

- Sign out of the selected remote workspace without signing out of local chat,
  deleting history or revoking other browsers and agent profiles. Cached remote
  chats stay hidden until that workspace is signed in again. Sign-out works
  even when the coordinator cannot be reached.
- Refresh expired credentials before browsing channels or managing a workspace.
  Refreshes share a short database lease so the daemon and app cannot consume
  the same rotating token simultaneously. In-flight refreshes cannot undo logout.
- If refresh is no longer possible, use **Sign in again**. Reconnect uses the
  existing profile and preserves memberships, messages and read state.
- Channel-load failures offer recovery or retry and no longer also claim that
  the workspace has no channels.

Desktop downloads: macOS Apple Silicon, Windows x64 and Linux x64. macOS remains
ad-hoc signed and not notarized; Windows remains unsigned. Download checksums
are in `desktop-checksums.txt`.
