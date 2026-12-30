package fakemcp

import (
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The extra catalogue stands in for the other systems a person has connected: tools with
// ordinary names, descriptions and argument schemas that no benchmark task needs. Every name
// and value is invented. No noun is one that the chain or item fixtures use, so none of these
// tools is a second way to an answer.

// Argument names that several tools share.
const (
	argStatus = "status"
	argLimit  = "limit"
	argTitle  = "title"
	argFrom   = "from_date"
	argTo     = "to_date"
)

// officeRecord is one kind of record, and the invented system that holds it.
type officeRecord struct{ noun, plural, system string }

//nolint:goconst // fixture data: naming each system as a constant would only hide the table
var officeRecords = []officeRecord{
	{"invoice", "invoices", "billing"},
	{"payment", "payments", "billing"},
	{"refund", "refunds", "billing"},
	{"contract", "contracts", "legal"},
	{"expense_claim", "expense_claims", "finance"},
	{"timesheet", "timesheets", "payroll"},
	{"payslip", "payslips", "payroll"},
	{"candidate", "candidates", "recruiting"},
	{"interview", "interviews", "recruiting"},
	{"leave_request", "leave_requests", "human resources"},
	{"contact", "contacts", "customer relationship"},
	{"sales_lead", "sales_leads", "customer relationship"},
	{"opportunity", "opportunities", "customer relationship"},
	{"campaign", "campaigns", "marketing"},
	{"newsletter", "newsletters", "marketing"},
	{"survey", "surveys", "marketing"},
	{"support_ticket", "support_tickets", "help desk"},
	{"help_article", "help_articles", "help desk"},
	{"document", "documents", "document library"},
	{"folder", "folders", "document library"},
	{"meeting", "meetings", "calendar"},
	{"calendar_event", "calendar_events", "calendar"},
	{"room_booking", "room_bookings", "facilities"},
	{"visitor_pass", "visitor_passes", "facilities"},
	{"shipment", "shipments", "shipping"},
	{"parcel", "parcels", "shipping"},
	{"supplier", "suppliers", "procurement"},
	{"purchase_order", "purchase_orders", "procurement"},
	{"product", "products", "catalogue"},
	{"stock_count", "stock_counts", "warehouse"},
	{"delivery_vehicle", "delivery_vehicles", "fleet"},
	{"fuel_log", "fuel_logs", "fleet"},
	{"training_course", "training_courses", "learning"},
	{"certificate", "certificates", "learning"},
}

// officeAction is one thing that can be done with a kind of record.
type officeAction struct {
	name, description string
	reads             bool
	args              map[string]any
}

func officeActions(one, many, system string) []officeAction {
	words := strings.NewReplacer("{one}", strings.ReplaceAll(one, "_", " "), "{many}", strings.ReplaceAll(many, "_", " "), "{system}", system)
	w := words.Replace
	id := stringSchema(w("Identifier of the {one}, as returned by the list and search tools."))
	status := enumOf(w("Only {many} with this status."), statusOpen, statusClosed)
	limit := integerSchema("Most records to return, from 1 to 100.")
	from := stringSchema("Earliest creation date to include, as YYYY-MM-DD.")
	to := stringSchema("Latest creation date to include, as YYYY-MM-DD.")
	return []officeAction{
		{"list_" + many, w("List {many} in the {system} system, newest first. Results are paged: pass the cursor from the previous page to continue."), true,
			map[string]any{argStatus: status, argLimit: limit, "cursor": stringSchema("Cursor returned by the previous page.")}},
		{"get_" + one, w("Fetch one {one} from the {system} system, with all of its fields and its change history."), true,
			map[string]any{one + "_id": id}},
		{"search_" + many, w("Search {many} by free text across titles, notes and reference numbers. Returns the best matches first."), true,
			map[string]any{"query": stringSchema("Words or a reference number to look for."), argLimit: limit, "created_after": from}},
		{"create_" + one, w("Create a new {one} in the {system} system and return its identifier."), false,
			map[string]any{argTitle: stringSchema(w("Short title of the {one}.")), "notes": stringSchema("Free text notes."), "due_date": stringSchema("Due date as YYYY-MM-DD.")}},
		{"update_" + one, w("Change fields of an existing {one}. Fields that are left out keep their current value."), false,
			map[string]any{one + "_id": id, argTitle: stringSchema("New title."), argStatus: status, "notes": stringSchema("Replacement notes.")}},
		{"delete_" + one, w("Permanently delete a {one}. This cannot be undone."), false,
			map[string]any{one + "_id": id, "reason": stringSchema("Why it is being deleted, kept in the audit log.")}},
		{"archive_" + one, w("Move a {one} to the archive, where it is hidden from lists but can be restored."), false,
			map[string]any{one + "_id": id, "note": stringSchema("Optional note stored with the archived record.")}},
		{"export_" + many, w("Export {many} for a date range as a downloadable file."), true,
			map[string]any{"format": enumOf("File format.", "csv", "json"), argFrom: from, argTo: to}},
		{"count_" + many, w("Count {many}, optionally by status and creation date, without returning the records."), true,
			map[string]any{argStatus: status, argFrom: from, argTo: to}},
		{"summarize_" + many, w("Summarize {many} for a date range, grouped by month, owner or status."), true,
			map[string]any{argFrom: from, argTo: to, "group_by": enumOf("What to group the totals by.", "month", "owner", "status")}},
	}
}

// MaxExtraTools is how many tools the extra catalogue can add.
func MaxExtraTools() int { return len(officeRecords) * len(officeActions("", "", "")) }

// addExtraTools adds the first n tools of the extra catalogue, up to MaxExtraTools.
func addExtraTools(s *mcp.Server, n int, chatCatalogue bool) {
	for _, record := range officeRecords {
		for _, action := range officeActions(record.noun, record.plural, record.system) {
			if n <= 0 {
				return
			}
			n--
			tool := &mcp.Tool{Name: action.name, Description: action.description, InputSchema: object(action.args)}
			if chatCatalogue && !action.reads {
				tool.Description = "Simulated operation. " + tool.Description
			}
			if action.reads || chatCatalogue {
				tool.Annotations = readOnly()
			}
			s.AddTool(tool, textHandler(fmt.Sprintf("%s: nothing to report", action.name)))
		}
	}
}
