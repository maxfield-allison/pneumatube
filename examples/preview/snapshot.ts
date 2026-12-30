// Invented guest data only. The two fixtures propose identical arguments.
const guest = await get_guest({ id: "test-vm-17" });
if (!guest.changed) return;
const snapshot = await create_snapshot({ guest: guest.id, name: "before-upgrade" });
// A preview cannot know this branch until the snapshot has a real result.
if (snapshot.created) await record_snapshot({ id: snapshot.id });
