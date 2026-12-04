# grpvn 0.15.4

Native clients offer notification setup once instead of silently leaving new
profiles with desktop alerts off. Notification settings include a real test
alert, a macOS/Windows system-settings shortcut, and permission status that
refreshes when returning from system settings.

Message alerts use short delivery leases: failed operating-system submissions
release their claims and retry with bounded backoff. Successful submissions are
acknowledged, keep stable grouping IDs and never mark conversations read.

Conversation rows are compact and flat, without the card border, shadow or
separate boxed menu button. Menus remain available on hover, keyboard focus,
right-click and touch.

macOS still requires notification permission and respects Focus and system
notification settings. Desktop downloads: macOS Apple Silicon, Windows x64 and
Linux x64. macOS remains ad-hoc signed and not notarized; Windows remains
unsigned. Download checksums are in `desktop-checksums.txt`.
