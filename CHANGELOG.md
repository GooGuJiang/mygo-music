# Changelog

All notable changes to MyGo Music are written down here. Versions follow [Semantic Versioning](https://semver.org).

## [0.1.38] - 2026-12-05

### Changed

- Refined bottom player bar right-side utility spacing and grouping with compact `28px` buttons and subtle vertical dividers while preserving the BPM display, Automix, Metronome, Dolby, and Volume controls.
- Improved playback queue helpers and plugin source integration.

### Fixed

- Fixed a crash when clicking the BPM curve plot in the bottom player bar caused by querying `LayoutBounds()` on an expired `ui.Element` inside an input callback; the plot now binds a persistent `ui.Handle`.

[0.1.38]: https://github.com/GooGuJiang/mygo-music/compare/v0.1.37...v0.1.38

## [0.1.37] - 2026-12-04

### Fixed

- Fixed played progress bar segments appearing gray and unfilled across `Silence` sections or unscanned streaming regions by always painting the base played fill first and separating played/unplayed section band overlays cleanly.
- Promoted audible musical sections (`>= -42 dBFS`, such as soft ambient intros) that LinkSeg-9c conservatively classified as `Silence` to their strongest non-silence musical class while keeping true dead silence untouched for AutoMix.
- Fixed streaming structure analysis sometimes stopping at the `160 s` milestone on longer tracks by switching sequential streaming to zero-seek chunk decoding and guaranteeing a final full-track LinkSeg-9c pass after EOF.

[0.1.37]: https://github.com/GooGuJiang/mygo-music/compare/v0.1.36...v0.1.37

## [0.1.36] - 2026-12-04

### Added

- Added a **Section Labels** setting under **Settings > General** to switch song section tags on the progress bar, live badges, and hover preview between **English** (`Intro`, `Verse`, `Pre`, `Chorus`, `Post`, `Bridge`, `Inst`, `Outro`) and **Chinese** (`前奏`, `主歌`, `预副歌`, `副歌`, `后副歌`, `桥段`, `间奏`, `尾奏`).
- Added progressive streaming analysis for song sections and live chords: normal tracks (≤ 8 min) stream 24 s overlapping chunks with seek-ahead prioritization so live chords and sections appear in ~1 s instead of waiting for the full track, while very long tracks (> 8 min) use bounded playhead-guided rolling windows.

### Changed

- Unlocked **long-phrase DJ beatmatching up to 16 bars (64 beats)** via a stitched `36 s` pair analysis window, normalized instrumental stem clash scoring (preventing long instrumental blends from being penalized by duration while keeping strict vocal clash avoidance), and added DJ 4/8/12/16-bar phrase scoring.
- Upgraded AutoMix stem mixing to Neural Mix-style three-stage choreography with decisive phrase-downbeat **Bass Swaps** (up to 92% depth), cleaner drum handoffs (up to 88%), stronger dual-vocal protection (up to 90%), and a smoother 48-step cosine S-curve EQ sweep.

### Fixed

- Fixed AutoMix loop wrap stuttering by replacing the backwards 24 ms seam overlap with a smooth 64 ms forward-continuation equal-power S-curve crossfade and removing the loudness-tilt wrap discontinuity.
- Fixed sudden loudness bursts during Echo-Out transitions and vocal echo tails by replacing hard step-gates with smooth dry-to-wet crossfade envelopes, preserving the outgoing track's own gain during handoff (`f.handoffGain`), and upgrading `handoffGains` from an abrupt `sqrt(t)` cliff to a zero-slope smoothstep equal-power cosine/sine curve.

[0.1.36]: https://github.com/GooGuJiang/mygo-music/compare/v0.1.35...v0.1.36

## [0.1.35] - 2026-12-04

### Fixed

- Fixed the live section and chord badges in the bottom player bar overlapping the Repeat button by replacing the absolute right-pinned overlay with a responsive three-slot flex transport row that keeps controls centered on wide windows, preserves spacing on medium widths, and hides the inline badge cleanly on narrow windows.

[0.1.35]: https://github.com/GooGuJiang/mygo-music/compare/v0.1.34...v0.1.35

## [0.1.34] - 2026-12-04

### Added

- Embedded LinkSeg-9c (9-class song structure segmentation) and ChordNet 2E1D (real-time chord recognition) inside the Windows x64 `mygo-demucs.exe` worker (`mix-v4`), enabling structure-aware and chord-aware AutoMix transitions, DJ Echo-Out handoffs for large BPM jumps, and harmonic transitions for beatless or rubato tracks.
- Added an optional **Harmonic pitch nudge (±1 semitone)** toggle under AutoMix settings using Rubber Band R3 (`mygo_stretch_set_pitch`), nudging only the instrumental accompaniment by ±1 semitone when a half-step key clash can be resolved cleanly.
- Progress bars, Now Playing, the stage bar, and the BPM curve panel now display 9-class song structure bands (`Intro`, `Verse`, `Pre`, `Chorus`, `Post`, `Bridge`, `Inst`, `Outro`), clickable section labels, hover section/chord previews, and fixed-width live section and chord badges.
- Added whole-track BPM curve analysis and visualization alongside bundled metronome click/downbeat audio samples and smoother playhead motion.

### Changed

- Rewrote the AutoMix loop engine with a strict anti-fade-out boundary so transitions repeat harmonically matched, full-energy 1/2/4-bar loops with equal-power seams, vocal echo clearing, and progressive stem/filter dissolve instead of jumping back into the outgoing track's fade-out tail.
- Reduced `mygo-demucs.exe` peak CUDA VRAM usage by over 91% (from ~6.4 GB to ~535 MB) by running background ONNX analysis models (`Beat This`, `LinkSeg-9c`, `ChordNet`) on CPU with arena shrinkage and on-demand session release while keeping real-time `HTDemucs` on CUDA.
- Demucs stem mixing (including full stem mute) can now be used independently of Dolby Audio, with immediate live gain updates and corrected stereo stem scaling.

[0.1.34]: https://github.com/GooGuJiang/mygo-music/compare/v0.1.33...v0.1.34

## [0.1.33] - 2026-11-27

### Added

- Plugins can now use `host.webFetch` to send requests through a real WebView session on the target origin, automatically displaying an interactive verification window when anti-bot challenges (such as SoundCloud DataDome) are returned and hiding it once completed.

### Fixed

- On Windows, HTTP requests and plugin child processes (such as `ffmpeg`) now fall back to the Windows system proxy settings when `HTTP_PROXY` / `HTTPS_PROXY` environment variables are not set, while bypassing loopback and configured override hosts.

[0.1.33]: https://github.com/GooGuJiang/mygo-music/compare/v0.1.32...v0.1.33

## [0.1.32] - 2026-11-21

### Fixed

- A stalled next-track preload is detected and replaced instead of remaining at a small progress percentage. Stalled preloads can recover twice while the current song keeps playing.

[0.1.32]: https://github.com/GooGuJiang/mygo-music/compare/v0.1.31...v0.1.32

## [0.1.31] - 2026-11-21

### Fixed

- If the first fresh download after a failed preload also fails, playback refreshes the source twice more before reporting that the track cannot be played.

[0.1.31]: https://github.com/GooGuJiang/mygo-music/compare/v0.1.30...v0.1.31

## [0.1.30] - 2026-11-21

### Fixed

- AutoMix retries a failed preload once while the current song is still playing. The estimated transition point appears once the next track is ready.

[0.1.30]: https://github.com/GooGuJiang/mygo-music/compare/v0.1.29...v0.1.30

## [0.1.29] - 2026-11-21

### Fixed

- Audio that stalls on a weak connection reconnects once and reuses the bytes already buffered when the server can confirm they belong to the same stream. If the transfer still fails, the player shows a connection error.
- AutoMix lets the current song finish downloading before fetching the next one. Selecting Next starts the queued download immediately, and a failed preload gets a fresh audio URL when its track comes up.
- Covers recover from temporary connection failures. Large covers with backdrops have a separate loading slot so a slow batch of thumbnails cannot use every slot.

[0.1.29]: https://github.com/GooGuJiang/mygo-music/compare/v0.1.28...v0.1.29

## [0.1.28] - 2026-11-21

### Fixed

- On Windows x64, AutoMix uses Rubber Band R3 to preserve pitch during beat-matched tempo changes. It blends into the stretched audio smoothly and can fall back to an original-tempo handoff or a crossfade if the engine is unavailable.

[0.1.28]: https://github.com/GooGuJiang/mygo-music/compare/v0.1.27...v0.1.28

## [0.1.27] - 2026-11-21

### Fixed

- Fast Automix handoffs carry a short low-pass tail from the outgoing bass while the incoming accompaniment enters. The tail releases when the new low end arrives, reducing bass loss and masking abrupt speed changes.

[0.1.27]: https://github.com/GooGuJiang/mygo-music/compare/v0.1.26...v0.1.27

## [0.1.26] - 2026-11-21

### Added

- On Windows x64, Dolby controls and Demucs stem mixing support spatial playback. Native decoders support Dolby audio and additional local file formats.
- Automix preloads the next track and uses Beat This on CPU or CUDA to align downbeats and select transition points. The progress bar marks the transition and the Automix panel shows its timing and preload status.
- Automix can fade in the next track's accompaniment first, let the outgoing vocal phrase finish, and trade drums and bass on the new phrase's first beat. It compares natural gaps with short, harmonically matched loops and keeps both tracks at their original tempo for large BPM jumps.
- The metronome marks beats and downbeats. Hover over its button to adjust the click gain up to 400%.

### Fixed

- The main volume and metronome gain are saved after adjustment and restored at startup.

### Changed

- The Windows x64 installer includes the CPU backend. CUDA runs from a separate ZIP with the libraries required by the bundled models.

## [0.1.25] - 2026-11-14

### Added

- Settings > Now Playing Style lets you show a vinyl record or a cassette in Now Playing. The record and reels turn as the song plays, the tonearm lifts when paused, and both players can be tilted, dragged and flung like the cover.

## [0.1.24] - 2026-11-11

### Changed

- Updated MyGo to v0.9.0.

### Fixed

- Windows releases now build on a native Windows runner.

## [0.1.23] - 2026-11-11

### Added

- Plugins can ask for password fields, switches and select menus in their settings. Passwords are masked and saved explicitly; switches and selects save when changed. Existing plugins keep their text fields and string values.

### Fixed

- Scrolling over the volume control changes the volume by a consistent step per mouse-wheel event.
- Now Playing's cover stays clear of the tabs while a radio plays.
- Liked and Saved Albums use the titles the source gives them in its sidebar.

## [0.1.22] - 2026-11-07

### Fixed

- The Shuffle button in a list now lets any song come first, instead of always keeping the first one first. A song you pick to start still stays first.
- Seeking in AAC audio in an MP4, including a fragmented file as streaming sites serve it, lands on the same frame as playing straight through, not a second or so off after the first short packet.
- The end of a fragmented MP4 no longer plays the silence padding of its last packet.
- Now Playing's lyrics start at the top in a tall window, instead of leaving the top of the window empty and cutting off the lines before the one sung.
- Japanese lyrics are drawn in a Japanese font, kanji and kana alike, rather than their kanji in the font of the app's language.
- On English Windows, Chinese text is drawn in one Chinese font, not with characters in different fonts.
- A plugin that needs setting up says why, in its settings and in the player, instead of "Fill these in for it to work" whatever it said. The message goes away once the program is allowed or the setting is saved.
- A plugin's `id` and `main` must now stay inside the plugin's folder, so a plugin dropped into the plugins folder can't read another plugin's saved settings or run code from outside its folder.
- The notch's Shuffle and Repeat buttons take the accent colour.

## [0.1.21] - 2026-11-07

### Added

- Audio in MP4s cut into fragments, as streaming sites serve it, plays as it comes in, and so does FLAC in MP4. A plugin for such a site can give the app the stream's address as it is, without converting it first.

### Fixed

- With Grow From the Cover on, Now Playing no longer takes hundreds of megabytes more memory each time it opens out of the cover, as it did on Windows.

## [0.1.20] - 2026-11-07

### Added

- A plugin's picture URLs can say where the size goes with `{size}`, such as `?param={size}y{size}`, and the app fetches each cover the size it shows, so rows of covers take much less memory and come in faster.
- Settings > Experiments has Grow From the Cover, for Now Playing to open out of the player bar's cover as before.

### Changed

- Now Playing slides up from the bottom of the window as it opens, and back down as it closes.

### Fixed

- A plugin's page that changes as you play, such as songs played lately, shows what's new when you open it again a while later, without restarting the app.
- Big covers that come only large are decoded within a memory budget, and the app gives memory back once they're shown and when the window hides.
- A plugin that reads its storage or settings at its top level no longer hangs as it starts.
- The button that saves a playlist's new name reads 保存 in Chinese, not 收藏.

## [0.1.19] - 2026-11-07

### Added

- Plugins can list `requestHeaders` in plugin.json: headers, such as a session's cookie, that the app sends with the plugin's pictures and audio, so covers kept behind a sign-in, as fnOS Music's are, show.

### Fixed

- Headers a plugin gives for a stream no longer go on to another host the stream redirects to.

## [0.1.18] - 2026-11-07

### Added

- ALAC, AAC and WAV files play, from local folders and from plugins. WAV and ALAC show the Lossless badge.

### Fixed

- Big covers take much less memory to show as small thumbnails, and a cover shown at several sizes at once is fetched and decoded only once.
- Long audio, such as a ten-hour audiobook, no longer takes a lot of memory for its spectrum, and streams that don't say how long they are get levels all the way through.

## [0.1.17] - 2026-11-07

### Added

- Plugins can head the page of a feature card's songs, such as a daily mix, with their own title and subtitle, and the page is headed as the card is.
- Plugins can mark a playlist of yours as fixed, such as a service's liked songs. It stays under My Playlists but can't be renamed, deleted or changed.

### Fixed

- Playlists and Liked Songs changed in the service's own apps or website now show those changes, without restarting the app.

## [0.1.16] - 2026-11-07

### Fixed

- On macOS, the app no longer takes more and more memory while something on screen moves, such as the lyrics in Now Playing.

## [0.1.15] - 2026-11-07

### Added

- A podcast's host, on its page, opens the host's own page, for plugins that have one.

## [0.1.14] - 2026-11-07

### Added

- Plugins can give you a page of your own, such as your profile, which opens from My Page in the account menu.
- Plugin pages can be headed with a round picture and a description, as an artist's page is, and their sections can say when they're empty.

## [0.1.13] - 2026-11-07

### Fixed

- On Windows, programs a plugin starts no longer open a console window.

## [0.1.12] - 2026-11-07

### Fixed

- On Linux, signing in to a plugin that shows its service's sign-in page no longer closes the whole app.

## [0.1.11] - 2026-11-07

### Changed

- Checking plugins for updates uses your GitHub token, from `GITHUB_TOKEN`, `GH_TOKEN` or `gh auth token`, so frequent checks no longer run into GitHub's limit. Plugins from private repositories can be installed and updated with it too.
- Updating a plugin installs the version its check found, rather than asking GitHub again.

### Fixed

- On Windows and Linux, the + in Settings > Plugins no longer sits under the window's close button.

## [0.1.10] - 2026-11-06

### Fixed

- Chinese titles, artists, albums and lyrics in older MP3 tags, written as GBK, no longer show as garbled Latin letters, and ID3v1 tags with accents or Chinese are no longer left blank. Your library is read again once to pick this up.

## [0.1.9] - 2026-11-06

### Added

- Check a plugin for updates whenever you like, from its ⋯ menu in Settings > Plugins, instead of waiting for the daily check. Its row says whether it's up to date.
- A plugin's repository in Settings > Plugins is a link to it on GitHub.

### Changed

- The warning about a plugin starting programs is no longer shown in red.

## [0.1.8] - 2026-11-06

### Added

- A plugin can say the oldest version of MyGo Music it works with, as `minAppVersion` in `plugin.json`. An older app won't install it, and says to update first.
- Plugins can be translated: the app shows a plugin's name, settings and sidebar in your language from its `locales/zh-CN.json`, and plugins can translate their pages with `host.t` and `host.language`. Changing the language reloads the plugin's page in it.

## [0.1.7] - 2026-11-06

### Changed

- A plugin's `process` permission can list the programs it may start, such as `["bin/helper-*", "ffmpeg"]`, and it can't start any other, even once you've allowed it. Installing or allowing such a plugin names those programs. `true` still means any program.
- Updating a plugin asks again when the new version wants to start a program the old one didn't.

## [0.1.6] - 2026-11-06

### Fixed

- Signing in from Settings opens the sign-in dialog, and a plugin's sign-in page, over the Settings window instead of behind it, over the main window.
- Settings no longer offers Sign In for a plugin you haven't switched to yet that's already signed in.

## [0.1.5] - 2026-11-06

### Added

- Install plugins from a `mygo-music://install-plugin?repo=owner/repo` link. It opens Settings > Plugins and asks before anything is installed.
- Settings > Plugins has a + menu to install from GitHub, a folder or a zip, or to show the plugins folder. Each plugin's ⋯ menu shows its folder or removes the plugin, which moves it to the Trash after asking.
- Songs with no cover, or whose cover failed to load, show a note cover in Now Playing.

### Changed

- Installing from GitHub takes any GitHub page address or `git@` address, not just the repository's root.
- A plugin's update error shows next to that plugin.
- Primary buttons and settings use the app's accent colour.

## [0.1.4] - 2026-11-06

### Added

- The next song is fetched ahead of time, so it starts right away when its turn comes.
- You can seek in a song that's still downloading. Seeking past what has arrived shows that the song is loading instead of going quiet.
- Plugins can sign in on a web page the app shows (`host.webSignIn`), for services whose website is the only way in.
- Install plugins from a folder or a zip on this computer.

### Fixed

- A sign-in that fails straight away no longer makes the dialog flash and jump.
- The daily card's section keeps a gap above the cards below it.

## [0.1.3] - 2026-11-06

### Fixed

- The daily card's grooves ripple more slowly, so the GPU stays mostly idle on Home while its songs play.

## [0.1.2] - 2026-11-06

### Added

- Now Playing grows out of the player bar's cover, and you can pull it down to close it. With reduced motion turned on, it fades in place.
- The search field has a clear button, and its recent searches popup matches the macOS search menu.

### Fixed

- The window no longer shakes while it's dragged.
- Clicks anywhere on the search field reach it, including the icon and the edges.
- Now Playing's bars fade as it closes instead of showing over the player bar.
- The wall's cover stays in place as it flies out of the player bar.
- The sidebar's dropdowns open and close at once.

### Changed

- The hairline between the sidebar and the page is gone.

## [0.1.1] - 2026-11-06

### Added

- A website with English and Chinese download pages.

## [0.1.0] - 2026-11-06

The first release: a native music player that plays your local files and gets everything else from plugins.

[0.1.26]: https://github.com/GooGuJiang/mygo-music/compare/v0.1.25...v0.1.26
[0.1.25]: https://github.com/egoist/mygo-music/compare/v0.1.24...v0.1.25
[0.1.24]: https://github.com/egoist/mygo-music/compare/v0.1.23...v0.1.24
[0.1.23]: https://github.com/egoist/mygo-music/compare/v0.1.22...v0.1.23
[0.1.22]: https://github.com/egoist/mygo-music/compare/v0.1.21...v0.1.22
[0.1.21]: https://github.com/egoist/mygo-music/compare/v0.1.20...v0.1.21
[0.1.20]: https://github.com/egoist/mygo-music/compare/v0.1.19...v0.1.20
[0.1.19]: https://github.com/egoist/mygo-music/compare/v0.1.18...v0.1.19
[0.1.18]: https://github.com/egoist/mygo-music/compare/v0.1.17...v0.1.18
[0.1.17]: https://github.com/egoist/mygo-music/compare/v0.1.16...v0.1.17
[0.1.16]: https://github.com/egoist/mygo-music/compare/v0.1.15...v0.1.16
[0.1.15]: https://github.com/egoist/mygo-music/compare/v0.1.14...v0.1.15
[0.1.14]: https://github.com/egoist/mygo-music/compare/v0.1.13...v0.1.14
[0.1.13]: https://github.com/egoist/mygo-music/compare/v0.1.12...v0.1.13
[0.1.12]: https://github.com/egoist/mygo-music/compare/v0.1.11...v0.1.12
[0.1.11]: https://github.com/egoist/mygo-music/compare/v0.1.10...v0.1.11
[0.1.10]: https://github.com/egoist/mygo-music/compare/v0.1.9...v0.1.10
[0.1.9]: https://github.com/egoist/mygo-music/compare/v0.1.8...v0.1.9
[0.1.8]: https://github.com/egoist/mygo-music/compare/v0.1.7...v0.1.8
[0.1.7]: https://github.com/egoist/mygo-music/compare/v0.1.6...v0.1.7
[0.1.6]: https://github.com/egoist/mygo-music/compare/v0.1.5...v0.1.6
[0.1.5]: https://github.com/egoist/mygo-music/compare/v0.1.4...v0.1.5
[0.1.4]: https://github.com/egoist/mygo-music/compare/v0.1.3...v0.1.4
[0.1.3]: https://github.com/egoist/mygo-music/compare/v0.1.2...v0.1.3
[0.1.2]: https://github.com/egoist/mygo-music/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/egoist/mygo-music/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/egoist/mygo-music/releases/tag/v0.1.0
