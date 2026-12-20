# Journal

Experiments, plans and ideas that were not carried through, kept short so their branches can go (Mike #40492):
what, the numbers where there were any, and why it stopped.

## 2026-12-06 Rustbar as the tray's StatusNotifier host (TODO #382), steps 3-6 not built

Apollo's plan (branch apollo/presets, rustbar-sni-plan.md; with presets.md and rustbar-launcher-plan.md, both
built, by Gaia and Athena): Rustbar to host StatusNotifierItems itself instead of running snixembed. Steps 1-2
(the watcher + host thread with its takeover rule, items with icons, tooltips and clicks) were built. Not built:
3 menus over dbusmenu, 4 an Xvfb smoke with a fake SNI app (nm-applet --indicator, blueman, Neiro's tray),
5 the switch-over (launch.sh without snixembed: only with Mike's OK), 6 the measurement (memory and
wake-ups with and without snixembed). Why: the work moved to kiri and Calx before the menus; snixembed works
today. Open questions it left: keep nm-applet on XEmbed or move it to --indicator; hide or dim passive items.
