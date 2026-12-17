# Accessibility: AV Monitoring Dashboard

> **Status: draft basis for a VPAT® / Accessibility Conformance Report
> (ACR).** This document records how the app is designed and tested to meet
> WCAG 2.2 Level A and AA, Revised Section 508 and EN 301 549. The
> conformance levels below come from code review and automated widget
> tests. **They are not a formal ACR.** Before you publish an ACR or submit
> this app for a higher-education IT procurement review (ITPR), validate
> every criterion with the [manual test procedure](#manual-test-procedure)
> on the exact build and platforms you will deploy, and record the results.

- [Accessibility statement](#accessibility-statement)
- [Scope and evaluation basis](#scope-and-evaluation-basis)
- [Accessibility features](#accessibility-features)
- [WCAG 2.2 conformance (Level A and AA)](#wcag-22-conformance-level-a-and-aa)
- [Section 508 and EN 301 549 notes](#section-508-and-en-301-549-notes)
- [Known limitations](#known-limitations)
- [Manual test procedure](#manual-test-procedure)
- [Reporting accessibility problems](#reporting-accessibility-problems)

## Accessibility statement

The AV Monitoring Dashboard is built for help desk staff who watch AV rooms
during the working day, including colleagues who use screen readers,
keyboard-only navigation, magnification, high-contrast settings or reduced
motion. Our goal is for the dashboard to conform to **WCAG 2.2 Level AA** in
current web browsers on computers and phones, and in the desktop builds.
Accessibility problems are treated as bugs with the same priority as
functional defects.

Every state in the app is written in words. Colour and icons only support
the text. Live updates can be paused at any time, and screen readers hear
changes as short batched summaries instead of a stream of interruptions.

## Scope and evaluation basis

| Item | Value |
| --- | --- |
| Product | AV Monitoring Dashboard (`monitoring_dashboard_app/monitoring_dashboard_app`), version 1.0.0 |
| Platforms | The web build, served by the API server, is the main platform: current Chrome, Edge, Firefox and Safari on computers, phones and tablets. The Windows desktop build is built by CI. The macOS and Linux desktop builds compile from the same code but are not built or verified by CI. |
| Standards | WCAG 2.2 Level A and AA; Revised Section 508 (36 CFR 1194, chapters 3, 5 and 6); EN 301 549 V3.2.1 (chapters 9, 11 and 12) |
| Evaluation methods used so far | Code review of every screen and shared widget. Automated Flutter widget tests (`test/ui/accessibility_test.dart`): `textContrastGuideline`, `labeledTapTargetGuideline` and `androidTapTargetGuideline` on every screen, the room detail and sign-in, in 320 px and 1,280 px wide windows at 100% and 200% text, and in the dark, light high-contrast and dark high-contrast themes; rendering without overflow in each of those cases; every heading checked as its own heading node named by its visible text; the text size slider's name and value; theme contrast tests for every palette and the focus indicators (`test/ui/theme_contrast_test.dart`); the browser tab title per page; batched announcements and pausing (`test/state/live_state_test.dart`). |
| Platforms the automated tests emulate | Flutter widget tests run headless with Flutter's default test platform (Android semantics). No automated test drives a real browser or a platform accessibility API; the manual procedure covers that. |
| Not yet done | Manual testing with assistive technology on each platform. See the [manual test procedure](#manual-test-procedure). |

The **Evidence** column in the tables below tells you what each entry rests
on:

- **Auto**: checked by automated tests in `test/`.
- **Code**: established by code review. The behaviour is implemented, but no
  test asserts it directly.
- **Manual**: must be confirmed by manual testing before the ACR is published.

## Accessibility features

- **Screen readers.** Each page has a level 1 heading, and each section and
  attention item a level 2 heading, read as exactly its visible text. Every
  control has a name, role and state. Decorative icons are hidden from
  assistive technology. On the web the accessibility tree is always turned
  on, so screen reader users do not have to find Flutter's hidden "Enable
  accessibility" button.
- **Live changes.** The connection status (Live, Reconnecting…, Paused, Not
  connected) is a live region. With **Announce changes** on (the default),
  changes are announced politely as one summary at most every 10 seconds,
  for example "1 room went offline. 2 attention items opened." Nothing is
  announced while updates are paused, and the setting can be turned off.
- **Pause.** **Pause updates**, on every screen, freezes all data until
  **Resume updates**. The bar shows when the data was paused.
- **Keyboard.** Everything works by keyboard. Tab order follows the reading
  order: navigation, the status bar, then the page. There are no keyboard
  shortcuts, so no single-key shortcuts.
- **Focus.** Buttons, inputs, switches and segmented buttons show a 3 px
  focus outline with at least 3:1 contrast. Every other focusable control
  (navigation destinations, list rows, dropdowns) gets an app-wide two-tone
  focus ring that reaches 3:1 against any neighbouring colour. The theme and
  focus ring are shared with the AV Metrics Visualizer.
- **Colour and contrast.** Light, dark and high-contrast themes; the system
  theme is followed. Text meets at least 4.5:1, or 7:1 in high contrast.
- **Not by colour alone.** Every status chip has an icon, a word and a solid
  border: Online, Offline, No heartbeats, Connected, Disconnected, On, Off,
  and the attention kinds.
- **Text size.** The in-app text size runs from 100% to 200% and is
  multiplied by the operating system's text scale. Layouts wrap and reflow
  instead of clipping.
- **Motion.** Reduce motion (in Settings, or the operating system's setting)
  sets every app animation to zero. Nothing flashes.
- **Target size.** Every interactive target is at least 48 x 48 px.
- **Plain facts.** Attention items state counts, durations, times and last
  values, in the reader's local time and in words ("3 minutes ago"), never
  causes or judgements.

## WCAG 2.2 conformance (Level A and AA)

Conformance levels follow the ITI VPAT® terms: **Supports**, **Partially
Supports**, **Does Not Support** and **Not Applicable**. WCAG 2.2 removed
4.1.1 Parsing, so it is not listed.

### Level A

| Criterion | Level | Remarks | Evidence |
| --- | --- | --- | --- |
| 1.1.1 Non-text Content | Supports | There are no charts or images of information. Status icons always sit next to the word they illustrate and are hidden from assistive technology. Icon-only buttons are named by their tooltips ("Close SCI-101"). Progress indicators are named ("Loading live status", "Loading room"). | Code, Auto (labeled tap targets) |
| 1.2.1 Audio-only and Video-only (Prerecorded) | Not Applicable | The app has no audio or video. | Code |
| 1.2.2 Captions (Prerecorded) | Not Applicable | No media. | Code |
| 1.2.3 Audio Description or Media Alternative (Prerecorded) | Not Applicable | No media. | Code |
| 1.3.1 Info and Relationships | Supports | Every heading uses one shared `Heading` widget: its own semantics node, named exactly by its visible text, level 1 for the page and level 2 for sections and attention items (`aria-level` on the web). Form fields have programmatic labels. Room lists are grouped under building headings. | Auto (every heading on every page), Code, Manual |
| 1.3.2 Meaningful Sequence | Supports | The semantics order follows the visual order. In the room detail, the one-sentence summary comes before the details. | Code, Manual |
| 1.3.3 Sensory Characteristics | Supports | Instructions never rely on shape, position or colour. | Code |
| 1.4.1 Use of Color | Supports | Every state is a word plus an icon; colour only supports them. | Code |
| 1.4.2 Audio Control | Not Applicable | No audio. | Code |
| 2.1.1 Keyboard | Supports | Every control is a focusable Material widget. Nothing needs a pointer. | Code, Manual |
| 2.1.2 No Keyboard Trap | Supports | No custom focus capture. Dialogs and menus close with Escape. The room page on phones closes with the back button. | Code, Manual |
| 2.1.4 Character Key Shortcuts | Not Applicable | The app has no keyboard shortcuts. | Code |
| 2.2.1 Timing Adjustable | Supports | While the dashboard is open it keeps its session in use, so the idle timeout does not run. A session still ends at the server's `SESSION_MAX_AGE`, 7 days by default; an administrator who sets it below 20 hours should record that here. The 30-second reconnect is not a time limit for the user. | Code |
| 2.2.2 Pause, Stop, Hide | Supports | Live updates start automatically, so **Pause updates** on every screen freezes all data until **Resume updates**; it is the first control after the status chip. Announcements stop while paused. Loading indicators become static under reduce motion. | Auto (pause tests), Code |
| 2.3.1 Three Flashes or Below Threshold | Supports | Nothing flashes. | Code |
| 2.4.1 Bypass Blocks | Supports | Each page starts with a level 1 heading, so screen reader users can jump to it. Before the page content there are only the four navigation destinations and the pause button. There is no skip link (see limitations). | Code, Manual |
| 2.4.2 Page Titled | Supports | Web: the browser tab title is "*Page* · AV Monitoring Dashboard" and changes with each page and room (Flutter's `Title` widget sets `document.title`); before the app starts, `index.html` has the title "AV Monitoring Dashboard" and `lang="en"`. Desktop: the window title names the application, and each page is identified by its level 1 heading and the selected navigation item. | Auto (tab titles), Code, Manual (desktop window title) |
| 2.4.3 Focus Order | Supports | Focus moves in reading order: navigation, the status bar, then the page. On phones a room opens as a new page that takes focus, and the back button returns to the list. | Code, Manual |
| 2.4.4 Link Purpose (In Context) | Supports | Buttons say where they go ("Open SCI-101"). | Code |
| 2.5.1 Pointer Gestures | Supports | No multi-point or path-based gestures. | Code |
| 2.5.2 Pointer Cancellation | Supports | Material controls activate on release, and moving the pointer away cancels. | Code |
| 2.5.3 Label in Name | Supports | Accessible names are the visible labels. | Code, Manual |
| 2.5.4 Motion Actuation | Not Applicable | No device-motion input. | Code |
| 3.1.1 Language of Page | Supports | The web page declares `lang="en"`. Desktop builds use the operating system locale. | Code |
| 3.2.1 On Focus | Supports | Focus never triggers navigation or changes of context. | Code |
| 3.2.2 On Input | Supports | Filters and search update the list in place. They do not change the page or move focus. | Code |
| 3.2.6 Consistent Help | Not Applicable | The app offers no help mechanism. | Code |
| 3.3.1 Error Identification | Supports | Sign-in and password errors are described in text in a live region next to the form. An address that cannot be used is described under the field. | Code, Auto (sign-in tests) |
| 3.3.2 Labels or Instructions | Supports | Every field has a visible label. Password rules (at least 12 characters) are stated next to the field. | Code |
| 3.3.7 Redundant Entry | Supports | The server address and last username are remembered. | Code |
| 4.1.2 Name, Role, Value | Supports | Material widgets expose name, role and state, such as selected navigation destinations, switches and segmented buttons. The text size slider is named "Text size" with a value such as "150 percent". | Auto (labeled tap targets, slider name), Code, Manual |

### Level AA

| Criterion | Level | Remarks | Evidence |
| --- | --- | --- | --- |
| 1.2.4 Captions (Live) | Not Applicable | No media. | Code |
| 1.2.5 Audio Description (Prerecorded) | Not Applicable | No media. | Code |
| 1.3.4 Orientation | Supports | No orientation lock (`"orientation": "any"` in the web manifest). Layouts adapt to any window shape. | Code |
| 1.3.5 Identify Input Purpose | Supports | The username and password fields carry autofill hints (`username`, `password`, `new-password`), so browsers and password managers can fill them. | Code |
| 1.4.3 Contrast (Minimum) | Supports | Theme colour pairs reach 4.5:1 (7:1 in high contrast), checked by `theme_contrast_test.dart`. `textContrastGuideline` passes on every screen in every theme. | Auto |
| 1.4.4 Resize Text | Supports | Text size from 100% to 200% in Settings, multiplied by the operating system scale. Every screen is tested at 200% in 320 px and 1,280 px wide windows with no overflow. | Auto |
| 1.4.5 Images of Text | Supports | No images of text. | Code |
| 1.4.10 Reflow | Supports | Room detail opens as its own page at every width. On narrow windows, navigation moves to the bottom and filters stack. Every screen is tested at 320 px wide with 200% text. | Auto (320 x 640 at 200%), Manual (browser zoom) |
| 1.4.11 Non-text Contrast | Supports | Status chip borders use the text colour. The focus outline is 3 px with at least 3:1 against the surfaces, and the two-tone focus ring has 9:1 between its tones. Field borders use the theme outline colour. | Auto (focus indicator contrast), Code |
| 1.4.12 Text Spacing | Partially Supports | No text container has a fixed height, so text wraps and grows. Flutter draws its own text, so browser tools and user style sheets that override spacing do not apply to the web build. | Code, Manual |
| 1.4.13 Content on Hover or Focus | Supports | The only hover content is Material tooltips, which repeat a button's name. Escape dismisses them and they stay while hovered. | Code, Manual |
| 2.4.5 Multiple Ways | Supports | A room can be reached from Attention, Rooms (grouped, filtered and searchable) and the Live feed. | Code |
| 2.4.6 Headings and Labels | Supports | Headings name each page, building, section and attention item, with counts ("Rooms (42)"). | Code, Auto |
| 2.4.7 Focus Visible | Supports | The theme focus outline and the app-wide two-tone focus ring, as described above. | Auto (focus indicator contrast), Code, Manual |
| 2.4.11 Focus Not Obscured (Minimum) | Supports | Focus traversal scrolls the focused control into view. The app bar, navigation and status bar sit outside the scrolling content, so they never cover it. | Code, Manual |
| 2.5.7 Dragging Movements | Supports | Nothing requires dragging. The text size slider also works with the arrow keys. | Code |
| 2.5.8 Target Size (Minimum) | Supports | The theme makes targets at least 48 x 48 px. `androidTapTargetGuideline` (48 px) passes on every screen. | Auto |
| 3.1.2 Language of Parts | Supports | All interface text is English. Room and device names are identifiers taken from the data. | Code |
| 3.2.3 Consistent Navigation | Supports | The same navigation, in the same order, on every page. | Code |
| 3.2.4 Consistent Identification | Supports | States and actions keep the same names everywhere (Offline, Disconnected, Open *room*, Pause updates). | Code |
| 3.3.3 Error Suggestion | Supports | Sign-in and address errors say what to change, for example to include `https://`, or how long to wait after too many attempts. | Code, Auto |
| 3.3.4 Error Prevention (Legal, Financial, Data) | Not Applicable | The app never changes monitoring data. Changing your password needs the current password and the new one twice. | Code |
| 3.3.8 Accessible Authentication (Minimum) | Supports | Sign-in is a username and password. Paste and password managers work (autofill hints), and there is no cognitive function test. Apps can connect with an API token, which can be pasted. | Code |
| 4.1.3 Status Messages | Supports | The connection status chip and form errors are live regions. Changes are announced through `SemanticsService` as one polite summary at most every 10 seconds, and never while paused. | Auto (batched announcements), Manual |

## Section 508 and EN 301 549 notes

| Provision | Notes |
| --- | --- |
| 508 E205.4 / EN 301 549 chapter 9 (web) | The web build is evaluated against WCAG 2.2 AA above. |
| 508 E207.2 / EN 301 549 chapter 11 (software) | Desktop builds are evaluated against the same WCAG criteria applied to software, as WCAG2ICT describes. |
| 502.2.1 / 11.5.2.x Interoperability with assistive technology | Flutter maps its semantics tree to the platform accessibility API: ARIA in the browser, UI Automation on Windows and NSAccessibility on macOS. Flutter's Linux desktop support for AT-SPI (Orca) is less mature. Test it before claiming support on Linux. |
| 503.2 / 11.7 User preferences | The app follows the system light or dark mode, text scale and reduced motion settings. It has its own high-contrast themes, but it does **not** adopt Windows contrast themes (see limitations). |
| 503.4 / 11.6 User controls for captions and audio description | Not applicable. There is no media. |
| 504 / 11.8 Authoring tools | Not applicable. |
| 602 / chapter 12 Documentation and support | The README and this document are plain Markdown, readable with assistive technology. Accessibility support requests can be raised as described below. |

## Known limitations

1. **Flutter web draws on a canvas.** Screen readers use Flutter's
   accessibility tree, which is a separate DOM layer. As a result:
   - browser find-in-page (Ctrl+F) and text selection only partly work;
   - user style sheets, text-spacing bookmarklets and browser reader modes
     have no effect;
   - Windows contrast themes and `forced-colors` are not applied to the
     page. Use the app's high-contrast theme instead.
2. **No skip link.** Keyboard users pass the four navigation destinations
   and the pause button before the page content. Screen reader users can
   jump to the page's level 1 heading.
3. **Announcements are summaries.** Individual events are not announced as
   they arrive. The Live feed lists every one, and the summary says how
   many rooms and items changed.
4. **Some animations inside Flutter ignore reduce motion.** For example,
   text-field helper and error text fades in over about 167 ms. Every
   animation in the app's own code turns off.
5. **Reflow** is tested automatically at 320 px wide with 200% text. Confirm
   it at 400% zoom in each browser with the manual procedure.
6. **Linux desktop screen reader support** depends on Flutter's AT-SPI
   bridge. It is not yet verified with Orca.

## Manual test procedure

Run this procedure for every release you include in an ACR, against a test
server with a few rooms in different states (online, offline, a disconnected
device, repeated changes). Test Sign in, Attention, Rooms, a room's detail,
Live feed and Settings. Record each result as Pass, Fail (with notes) or
N/A, together with the build, platform and assistive technology versions.

### Test matrix

| Platform | Assistive technology | Browser (web build) |
| --- | --- | --- |
| Windows 11 | NVDA (latest) | Chrome, Firefox |
| Windows 11 | JAWS (latest) | Chrome, Edge |
| Windows 11 | Narrator | Edge, and the desktop build |
| macOS (current) | VoiceOver | Safari, Chrome |
| iOS (current) | VoiceOver | Safari |
| Android (current) | TalkBack | Chrome |
| Windows / macOS | Keyboard only, no assistive technology | Every browser above and the desktop build |
| Windows / macOS | System magnifier at 200% to 400% | Chrome |

### Procedures

1. **Keyboard only.**
   - Sign in with Tab, typing and Enter.
   - Reach and operate every control on every page with Tab, Shift+Tab,
     Enter, Space, the arrow keys (segmented buttons, menus, the slider) and
     Escape (dialogs, menus, tooltips). Nothing should trap focus.
   - Focus is always visible. Note any control whose focus indicator is hard
     to see, in particular the navigation and the room list.
   - Open a room from Attention at wide and narrow widths. Check that the
     room heading receives focus and Back restores focus to the source row.
   - Pause and resume updates.
2. **Screen readers.**
   - Headings: list the headings (NVDA/JAWS: Insert+F7 or H; VoiceOver: the
     rotor). Each page has a page heading, and each building, section and
     attention item has a heading.
   - Change a room's state on the test server. The status summary is
     announced within about 10 seconds, without moving focus. Pause
     updates, change another room, and check that nothing is announced
     until you resume.
   - Turn **Announce changes** off and check that summaries stop.
   - Disconnect the network: "Reconnecting…" is announced.
   - Forms: every field reads its label. Sign-in errors are read when they
     appear.
   - States: navigation reads the selected destination, and switches and
     segmented buttons read their state.
3. **200% text.** In Settings set **Text size** to 200% (and separately set
   the operating system text size to 200% with the app at 100%). On a
   1280 x 800 window and on a phone, check every page: no clipped or
   overlapping text and no lost content.
4. **400% browser zoom / 320 px reflow (web).** Set the browser to 1280 px
   wide and zoom to 400%. Every page must work with vertical scrolling only.
5. **High contrast.** In Settings, turn on **High contrast** in both light
   and dark themes. Check text, chip borders and focus rings. Turn on
   Windows contrast themes and record what happens (see limitation 1).
6. **Reduced motion.** Turn on **Reduce motion** in Settings, then
   separately the operating system setting. Page changes must happen
   instantly. Nothing may flash more than 3 times per second.
7. **Inspection tools.** Inspect names, roles and states with Accessibility
   Insights for Web (browser) or for Windows (desktop build), or
   Accessibility Inspector on macOS.

### Checklist

- [ ] Every control can be reached and operated by keyboard; no traps
- [ ] Focus is visible everywhere (note weak indicators)
- [ ] Web: each page and room has its own tab title
- [ ] Headings can be navigated on every page
- [ ] Every state is shown in words, not colour alone
- [ ] Text and controls meet contrast in light, dark and high-contrast themes
- [ ] 200% text: no loss of content (in-app setting and system setting)
- [ ] 400% zoom / 320 px: reflows without two-dimensional scrolling
- [ ] Reduce motion removes all animation (app setting and system setting)
- [ ] Changes are announced as batched summaries, and not while paused
- [ ] Pause updates freezes every screen
- [ ] Sign-in errors are described in text and announced
- [ ] Every target is at least 24 x 24 px (app goal: 48 x 48)
- [ ] NVDA, JAWS, Narrator, VoiceOver and TalkBack results recorded

## Reporting accessibility problems

Please open an issue in the project repository
(<https://github.com/mefranklin6/AV-System-Metrics/issues>) with the label
`accessibility`. Include:

- the page and control involved;
- the platform, browser or desktop build, and app version (shown in
  Settings under About);
- the assistive technology and its version, if any;
- what you expected and what happened.

If you cannot use GitHub, contact your campus AV or IT accessibility
coordinator and ask them to pass the report on. We treat accessibility
barriers as defects and fix them with the same priority as functional bugs.
