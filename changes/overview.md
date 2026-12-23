# Overview: failed deploys

**Changed**

- A deploy that fails while the old version keeps serving is shown calmly, as a
  rejected new version. Red is kept for services that are down.
- A failed deploy keeps the last lines its container printed, and the overview
  shows them.
- A failure you have seen can be dismissed from the overview. Its history and
  logs stay.
