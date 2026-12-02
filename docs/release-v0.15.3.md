# grpvn 0.15.3

Message formatting stays readable in dark mode. Bold text now inherits its
surrounding text color, and headings, quotes, tables, inline code and syntax
highlighting use shared theme colors instead of light-only values.

- Define the main palette once, with semantic text, message, surface and code
  colors for both themes. Attachment names and thread labels use the same roles.
- Check rendered markdown contrast in Light, Dark and System modes, including
  nested bold text, lists, tables and highlighted code.
- Includes the desktop sign-out, expired-workspace screen and existing-profile
  recovery fixes from 0.15.1 and 0.15.2.

Desktop downloads: macOS Apple Silicon, Windows x64 and Linux x64. macOS remains
ad-hoc signed and not notarized; Windows remains unsigned. Download checksums
are in `desktop-checksums.txt`.
