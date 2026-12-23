# Panel on a phone, and a quicker start

**Changed**

- The bars at the top and bottom of the screen are solid; the page no longer
  shows through them, in any theme.
- Everything to tap is at least 40 pixels high, no page scrolls sideways down to
  360 pixels wide, and the open tab is always in view.
- Dialogs stay above the keyboard, with their buttons in reach.
- The first script the panel loads is about half as big. Other pages are fetched
  while you look at the first one.
- An address with an environment that doesn't exist says so. Before, it looked
  like an empty one.

**Not tested**

- Real phones: checked in Chromium at 390 and 360 pixels, with the screen cut to
  420 pixels to stand in for the keyboard.
