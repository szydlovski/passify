# Panel: what you edit is what is saved

**Changed**

- **Raw .env** keeps every value as it is, also with quotes, backslashes or line
  breaks. A value in quotes may span lines, and `\n` in double quotes is a line
  break, as in other .env tools.
- Deleting a service says where its data stays, and that a new service with the
  same name starts empty. Only a compose stack gets its volumes back by name.
  A bucket's files can be deleted with it.
- When two people edit at once, neither save undoes the other: shared variables
  and alert settings save only what you changed, and a service that was saved
  elsewhere says so, with a way on.
- The live log goes on after a restart.
- Unsaved settings of a service are still there when you come back from another
  page. Closing a window you typed in asks first, and the keyboard stays inside
  an open window.
- A CPU limit such as 0.5 can be typed, and JSON on its way to being valid no
  longer closes the page.
- Read-only sign-ins no longer see buttons that would be refused.

**To do by hand**

- If you saved variables as Raw .env before, look at values with quotes,
  backslashes or line breaks: earlier versions added backslashes to them.

**Decisions**

- `# text` after a value without quotes stays part of the value, as before.
- When you and someone else changed the same shared variable, yours is saved
  after a warning. The same alert setting: the last one saved counts.
- Unsaved settings are kept in the open tab only, until it is reloaded or you
  sign out.

**Not tested**

- Screen readers. Browsers other than Chromium.
