package fakemcp

import "github.com/modelcontextprotocol/go-sdk/mcp"

// The inventory fixture has repeated records and headings so that counting
// text lines alone gives a different answer than counting distinct IDs.
func addProxmoxInventory(server *mcp.Server) {
	server.AddTool(textTool("proxmox_get_nodes",
		"List Proxmox nodes as text. Each block has '- Node: name' and '- Status: ONLINE' or OFFLINE."),
		textHandler("- Node: pve-test-01\r\n- Status: ONLINE\r\n"+
			"- Node: pve-test-02\r\n- Status: ONLINE\r\n"+
			"- Node: pve-test-03\r\n- Status: OFFLINE\r\n"+
			"- Node: pve-test-01\r\n- Status: ONLINE\r\n"))
	server.AddTool(textTool("proxmox_get_vms",
		"List Proxmox VMs as text. Records are '[vm] name (ID: 123)'; the Virtual Machines heading has no ID."),
		textHandler("[vm] prior scan (ID: 100)\n[vm] Virtual Machines\n"+
			"[vm] atlas (ID: 103)\n[vm] birch (ID: 110)\n[vm] atlas (ID: 0103)\n[vm] cedar (ID: 119)\n"))
}
