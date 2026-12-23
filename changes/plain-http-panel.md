# Found by the panel's browser tests

**Fixed**

- Deploying, saving a service and copying work when the panel is opened as
  `http://<server address>:7171`, as right after an install. Browsers leave
  features out on such addresses that the panel relied on.
- Taking an environment's last domain away no longer leaves the requests of
  that moment without an answer.
- A long address in a notice, a failed deploy or the recent activity no longer
  makes the page wider than a phone.
- While a service is being deleted, the lists of services and projects no
  longer answer "not found" for a moment, and other deploys' routes still load.
- Read-only sign-ins no longer see **Back up now**, **Restore…** and
  **Add environment**, which were refused anyway.
- After an update from before 1.4.1, a site could hang on connections the proxy
  had kept from before.
