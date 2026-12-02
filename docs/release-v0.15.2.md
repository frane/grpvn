# grpvn 0.15.2

An expired desktop workspace now shows a sign-in screen instead of looking
connected while displaying cached remote conversations.

- Hide the selected workspace's channels, DMs, message history, composer and
  management actions when its sign-in expires or it is signed out.
- Check the workspace session before opening its cached conversation, and
  handle authentication failures across the whole workspace rather than only
  inside the dialog that encountered them.
- Refuse cached remote reads and writes while sign-in is required. Keep local
  chat available, and retain saved history for the same account after reconnecting.
- Preserve the workspace in the selector, with sign-in and sign-out available
  from its menu.

Includes the desktop logout, rotating-token refresh and existing-account
reconnection fixes from 0.15.1.

Desktop downloads: macOS Apple Silicon, Windows x64 and Linux x64. macOS remains
ad-hoc signed and not notarized; Windows remains unsigned. Download checksums
are in `desktop-checksums.txt`.
