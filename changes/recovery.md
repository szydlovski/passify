# Recovery and speed

## Fixed
- A stack with a domain lost its connections for a moment, and answered 502, whenever any service was deployed. Passify took its containers off their network and put them back each time, because Docker's list doesn't say which names a container answers to. It asks the container now, and only once.
- When Passify was stopped at a bad moment (a crash, a power cut), a version that had never become healthy could go live at its next start, and the site answered 502. Passify now notes which container serves, and goes back to that one.
- Services whose deploy, start, stop or restart was cut off are put right when Passify starts: containers that never served go, a database that was stopped for its new version starts again, and a start or a stop is finished. That includes stacks, and services that were on their way to another server. It shows as "clean up" in the service's activity, and is tried a few times when it fails. A deploy started meanwhile waits for it.
- After a crash, Passify waits only for containers it was stopping at that moment, not for all that run. It writes each stop down first.
- A service whose deploy was cut off while its server is away is put right once that server is back, also when something else was tried on it meanwhile. A push that waits for the service is kept until then. It holds back no other service of the same `passify.json`.
- A service with data could stay down when Passify was stopped, or a deploy was cancelled, just while Docker was still ending the old container. Passify now waits for that end and starts the container again.
- An update no longer cuts off a deploy that began while it was downloading: it waits for it, or isn't installed. No operation starts between the swap and the restart.
- Updates of Passify and of agents failed now and then with "text file busy". They run now, so a second server follows at once. Agents still on 1.6.4 can meet it one last time; they try again within the hour.
- Two updates at the same moment can't mix: the first one that is complete is installed, the other is told.
- An update that can't be recorded, on a full disk for example, isn't installed.
- A stack's container that had lost its network because of such a stop stayed off it, and the site was down until the next deploy. It gets its network back.
- When a start fails its health check, the site no longer answers 503 while the container runs: Passify shows it as running, and says that it isn't healthy.
- A restart of Passify made the proxy load its routes twice, which could cost a visitor a connection. It loads them once now, and not at all when nothing changed.
- When a deploy to another server failed or was cut off, the service kept an address on that server, and its site answered 502. It keeps the one it has.
- A proxy that was removed or stopped comes back within seconds. Before, every site was down until Passify was started again.
- When Docker doesn't answer, service pages say so after 5 seconds instead of waiting half a minute, and the state is "unreachable", not "missing".
- An update of Passify (or of a server's agent) that is cut off, by a power cut for example, always leaves a version that starts. The new file is on the disk before it takes the old one's place, and the swap is a single step.
- Deleting a compose stack left its folder with its variables on the disk. The folder goes now, on every server the stack was on; folders of stacks deleted earlier are cleared when Passify starts. When you delete a stack without its data and it keeps data in that folder, only what Passify wrote there goes.
- Deleting a stack with its data also deletes volumes that its compose file doesn't name any more, such as the old one of a database that moved out.
- A deploy or a backup that ends while the server's disk is full is shown as ended, with the reason, and is written down once there is space. Before, it could stay "running", and `passify up` kept waiting for it.
- What fails because the disk is full says so, whatever the program that ran out of space reported.

## Changed
- Pages with many services are faster: everybody who asks for the state of the services gets it from one list, which is read again when a container changes.
- Databases use less CPU when idle: their health is checked every 30 seconds, and every 2 seconds only while they start. A database that stops answering is marked unhealthy after about a minute and a half. Running databases change at their next deploy. Docker before version 25 keeps the old check.
- CPU and memory of a service show at once. Docker used to need one to two seconds for each look.

## Decisions
- "clean up" never deploys or deletes data. It leaves deletes and restores that were cut off to their owner, who can start them again.
- When Compose was cut off while it replaced a container that is still there, the old one runs again and the new one goes: two must never use the same data.
- When no container of a service is known to have served, "clean up" removes nothing.
- A failure counts as caused by a full disk when less than 256 MB are free right after it. Only the main server's disk is looked at.

## Not tested
- Docker before version 25 (the old health check is used there, but it ran on 29 only).
- A real power cut during an update.
