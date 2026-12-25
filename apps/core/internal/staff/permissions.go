package staff

import "slices"

// Role is the role of a staff user. Roles are fixed in code.
type Role string

// The roles.
const (
	Owner    Role = "owner"
	Finance  Role = "finance"
	Support  Role = "support"
	Catalog  Role = "catalog"
	Readonly Role = "readonly"
)

// Permission allows one group of operations of the Admin API.
type Permission string

// The permissions, with the names that api/openapi/admin.yaml gives them.
const (
	// Self is the permission to work on the own account, which every role has.
	Self Permission = "self"

	ManageStaff          Permission = "staff.manage"
	ViewOrgs             Permission = "orgs.view"
	SuspendOrgs          Permission = "orgs.suspend"
	RequestOrgLimits     Permission = "org_limits.request"
	ApproveOrgLimits     Permission = "org_limits.approve"
	ViewUsers            Permission = "users.view"
	DisableUsers         Permission = "users.disable"
	ViewWallets          Permission = "wallets.view"
	ViewApprovals        Permission = "approvals.view"
	ViewInferenceRequest Permission = "requests.view"
	ViewAuditLog         Permission = "audit.view"
	ViewCatalog          Permission = "catalog.view"
	EditCatalog          Permission = "catalog.edit"
	ProbeRoutes          Permission = "routes.probe"
	ViewPrices           Permission = "prices.view" // and exchange rates, as the next two
	RequestPrices        Permission = "prices.request"
	ApprovePrices        Permission = "prices.approve"
	ViewSettings         Permission = "settings.view"
	EditSettings         Permission = "settings.edit"
	ApproveSettings      Permission = "settings.approve"
	ViewGateway          Permission = "gateway.view"

	// For the routes that decide an approval request of any kind. The kind needs its own permission as
	// well, for example ApprovePrices; see approvals.Kind.
	DecideApprovals   Permission = "approvals.decide"
	WithdrawApprovals Permission = "approvals.withdraw"
)

var everyRole = []Role{Owner, Finance, Support, Catalog, Readonly}

// matrix is the permission matrix of docs/SECURITY.md, section 5.4, for what exists. A test
// compares it with the matrix of the API contract.
var matrix = map[Permission][]Role{
	Self:                 everyRole,
	ManageStaff:          {Owner},
	ViewOrgs:             everyRole,
	SuspendOrgs:          {Owner, Support},
	RequestOrgLimits:     {Owner, Support},
	ApproveOrgLimits:     {Owner, Support},
	ViewUsers:            everyRole,
	DisableUsers:         {Owner, Support},
	ViewWallets:          {Owner, Finance, Support, Readonly},
	ViewApprovals:        everyRole,
	ViewInferenceRequest: everyRole,
	ViewAuditLog:         {Owner, Finance, Readonly},
	ViewCatalog:          everyRole,
	EditCatalog:          {Owner, Catalog},
	ProbeRoutes:          {Owner, Catalog},
	ViewPrices:           everyRole,
	RequestPrices:        {Owner, Finance, Catalog},
	ApprovePrices:        {Owner, Finance},
	ViewSettings:         {Owner, Readonly},
	EditSettings:         {Owner},
	ApproveSettings:      {Owner, Finance},
	ViewGateway:          everyRole,
	DecideApprovals:      {Owner, Finance, Support},
	WithdrawApprovals:    {Owner, Finance, Support, Catalog},
}

// May reports whether a role has a permission. An unknown role or permission has none.
func (r Role) May(p Permission) bool { return slices.Contains(matrix[p], r) }

// Permissions returns what a role may do, in alphabetical order and without Self. The console hides
// the rest; the server decides.
func (r Role) Permissions() []Permission {
	granted := []Permission{}
	for p := range matrix {
		if p != Self && r.May(p) {
			granted = append(granted, p)
		}
	}
	slices.Sort(granted)
	return granted
}
