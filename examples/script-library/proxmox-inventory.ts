const NODE_HEADING = /^\s*-\s*Node:\s*(\S.*?)\s*$/;
const STATUS_LINE = /^\s*-\s*Status:\s*(.*?)\s*$/;
const VM_HEADING = /^\[vm\] Virtual Machines\s*$/;
const VM_RECORD = /^\[vm\]\s.*\(ID:\s*(\d+)\)$/;

type Status = "ONLINE" | "OFFLINE";

function splitLines(text: unknown, label: string): string[] {
  if (typeof text !== "string") {
    throw new Error(`${label} result is not a string`);
  }
  return text.split(/\r?\n/);
}

if (typeof args?.include_offline !== "boolean") {
  throw new Error("include_offline must be a boolean");
}

// Nodes: validate each block on its own, then merge by name.
const nodeLines = splitLines(await proxmox_get_nodes({}), "proxmox_get_nodes");
const byName = new Map<string, Status>();
let blockCount = 0;
let block: { name: string; status: Status | null } | null = null;

function closeBlock(): void {
  if (block === null) return;
  if (block.status === null) {
    throw new Error(`Node block ${blockCount} has no status`);
  }
  const prior = byName.get(block.name);
  if (prior !== undefined && prior !== block.status) {
    throw new Error(`Node block ${blockCount} conflicts with an earlier block`);
  }
  byName.set(block.name, block.status);
  block = null;
}

for (const line of nodeLines) {
  const heading = NODE_HEADING.exec(line);
  if (heading) {
    closeBlock();
    blockCount += 1;
    block = { name: heading[1], status: null };
    continue;
  }
  const match = STATUS_LINE.exec(line);
  if (!match) continue;
  if (block === null) {
    throw new Error("Status line appears before any node heading");
  }
  const value = match[1];
  if (value !== "ONLINE" && value !== "OFFLINE") {
    throw new Error(`Unknown status in node block ${blockCount}`);
  }
  if (block.status !== null && block.status !== value) {
    throw new Error(`Conflicting statuses in node block ${blockCount}`);
  }
  block.status = value;
}
closeBlock();

if (blockCount === 0) {
  throw new Error("No node blocks in node response");
}

let online = 0;
let offline = 0;
for (const status of byName.values()) {
  if (status === "ONLINE") online += 1;
  else offline += 1;
}

// The heading starts the VM section. Every nonblank line after it must be a record.
const vmLines = splitLines(await proxmox_get_vms({}), "proxmox_get_vms");
const headingIndex = vmLines.findIndex((line) => VM_HEADING.test(line.trim()));
if (headingIndex < 0) {
  throw new Error("VM response has no VM section heading");
}

const vmIds = new Set<string>();
for (let index = headingIndex + 1; index < vmLines.length; index += 1) {
  const line = vmLines[index].trim();
  if (line === "") continue;
  const record = VM_RECORD.exec(line);
  if (record === null) {
    throw new Error(`Unrecognized VM record on line ${index + 1}`);
  }
  vmIds.add(record[1].replace(/^0+(?=\d)/, ""));
}

return {
  online_nodes: online,
  offline_nodes: args.include_offline ? offline : 0,
  vm_count: vmIds.size,
};
