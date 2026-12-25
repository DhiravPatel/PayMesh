package checkout

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
)

// The public page of a payment page: GET /page/{slug} shows it, POST /page/{slug} checks what the
// customer chose and entered, saves it as an order and continues to a checkout session. The form
// works without JavaScript; page.js only adds the running total.

const (
	pageSessionTTL = linkSessionTTL
	showStockBelow = 11  // "3 left" is shown for the last ten
	maxDescription = 255 // bytes of a session's description; a title of 100 letters can be longer
)

// formView is what the template shows of a payment page.
type formView struct {
	Paragraphs []string
	Closed     string // why the page takes no orders ("": it does)
	Items      []itemView
	Asks       []askView
	Button     string
	Currency   string
	Exponent   int
	One        bool // one item at a fixed price, in quantity one: the total is its price
	Coupon     *couponView
}

// couponView is the discount code field of a page that accepts codes.
type couponView struct {
	Value, Error string
	// The code applied, and what it takes off, for page.js: a percentage in basis points or an amount.
	Applied    string
	Label      string // "Discount (SAVE10)"
	Off        string // formatted, of the total shown
	PercentOff int
	AmountOff  int64
}

// itemView is one item of the form.
type itemView struct {
	ID, Name, Description string
	Price                 string // formatted; of the suggestion when the customer chooses
	Choice, Required      bool
	Minor                 int64 // the fixed price, for page.js
	Max                   int   // quantity
	Min                   int
	Quantity              string // the input's value; "1" checks a checkbox
	Amount                string // the input's value, in major units
	Help, Error           string
	SoldOut               bool
}

// askView is one input of the form besides the items: a contact detail or a field of the merchant.
type askView struct {
	Name, Label, Type, Value, Error string
	Autocomplete                    string
	Required                        bool
	Options                         []choice
	MaxLength                       int
}

// pageBySlug finds a page from its public address (system lookup: the tenant is unknown), with its
// items and how many of each payments in progress hold.
func (s *Service) pageBySlug(ctx context.Context, slug string) (*payPage, map[string]int64, error) {
	if !slugRe.MatchString(slug) {
		return nil, nil, db.ErrNotFound
	}
	var p *payPage
	if err := s.db.System(ctx, func(tx db.Tx) (err error) {
		p, err = scanPage(tx.QueryRow(ctx, `SELECT `+pageCols+` FROM payment_pages WHERE slug = $1`, slug))
		return err
	}); err != nil {
		return nil, nil, err
	}
	var held map[string]int64
	err := s.db.TenantRead(ctx, p.scope(), func(tx db.Tx) error {
		if err := loadItems(ctx, tx, p.scope(), p); err != nil {
			return err
		}
		if !slices.ContainsFunc(p.Items, func(it *PageItem) bool { return it.Stock != nil }) {
			return nil
		}
		var err error
		held, err = heldStock(ctx, tx, p.scope(), p.ID, "")
		return err
	})
	return p, held, err
}

// left is how many of it can still be ordered (at most its max_quantity).
func left(it *PageItem, held map[string]int64) int {
	n := int64(it.MaxQuantity)
	if it.Stock != nil {
		n = min(n, max(*it.Stock-it.Sold-held[it.ID], 0))
	}
	return int(n)
}

func (s *Service) handlePage(w http.ResponseWriter, r *http.Request) error {
	p, held, err := s.pageBySlug(r.Context(), r.PathValue("slug"))
	if err != nil {
		return err
	}
	return s.showPage(w, r, p, held, &pageForm{first: true})
}

// pageForm is a submitted form: the values to show again, the problems found, and the result.
type pageForm struct {
	first   bool // not submitted yet: show the suggestions
	values  url.Values
	errs    map[string]string // input name → message
	lines   []OrderLine
	details orderDetails
	total   int64
	coupon  *pageCoupon
	off     int64 // what the coupon takes off total
}

func (f *pageForm) fail(input, msg string) {
	if f.errs == nil {
		f.errs = map[string]string{}
	}
	if f.errs[input] == "" {
		f.errs[input] = msg
	}
}

// value is the trimmed text of an input. A card number typed into one is neither kept nor shown
// again (REQ-PCI-001).
func (f *pageForm) value(input string, atMost int) string {
	v := strings.TrimSpace(strings.ToValidUTF8(f.values.Get(input), ""))
	v = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' || r == 0x7f {
			return -1
		}
		return r
	}, v)
	if sdk.ContainsPAN(v) {
		f.values.Set(input, "")
		f.fail(input, "Do not enter card numbers here. You enter your card details on the payment page.")
		return ""
	}
	if len([]rune(v)) > atMost {
		f.fail(input, fmt.Sprintf("This can be at most %d characters.", atMost))
		return ""
	}
	return v
}

const maxPageName = 200

var contactAsks = []struct {
	name, label, typ, autocomplete string
	atMost                         int
	of                             func(CustomerFields) string
}{
	{"name", "Name", "text", "name", maxPageName, func(c CustomerFields) string { return c.Name }},
	{"email", "Email", "email", "email", 254, func(c CustomerFields) string { return c.Email }},
	{"phone", "Phone", "tel", "tel", 20, func(c CustomerFields) string { return c.Phone }},
}

func fieldMax(typ string) int {
	if typ == "textarea" {
		return 1000
	}
	return 200
}

var pageNumberRe = regexp.MustCompile(`^-?[0-9]{1,15}(\.[0-9]{1,6})?$`)

// read checks a submitted form against page p.
func (f *pageForm) read(p *payPage, held map[string]int64) {
	for _, it := range p.Items {
		f.readItem(p, it, left(it, held))
	}
	if len(f.lines) == 0 && len(f.errs) == 0 {
		f.fail("", "Choose at least one item.")
	}
	if f.total > 0 && sdk.ValidateAmount(f.total) != nil {
		f.fail("", "The total is too large.")
	}
	for _, a := range contactAsks {
		ask := a.of(p.Collect)
		if ask == askOff {
			continue
		}
		v := f.value(a.name, a.atMost)
		if v == "" {
			if ask == askRequired {
				f.fail(a.name, "Enter your "+strings.ToLower(a.label)+".")
			}
			continue
		}
		cp := customers.Params{}
		switch a.name {
		case "name":
			f.details.Name, cp.Name = v, &v
		case "email":
			f.details.Email, cp.Email = v, &v
		default:
			f.details.Phone, cp.Phone = v, &v
		}
		if cp.Validate() != nil {
			f.fail(a.name, map[string]string{"name": "This name is too long.", "email": "Enter a valid email address, for example name@example.com.",
				"phone": "Enter your phone number with the country code, for example +91 98765 43210."}[a.name])
		}
	}
	for _, q := range p.Fields {
		input := "f_" + q.Key
		v := f.value(input, fieldMax(q.Type))
		if v == "" {
			if q.Required {
				f.fail(input, "This is required.")
			}
			continue
		}
		switch q.Type {
		case "number":
			if !pageNumberRe.MatchString(v) {
				f.fail(input, "Enter a number.")
			}
		case "date":
			if _, err := time.Parse(time.DateOnly, v); err != nil {
				f.fail(input, "Enter a date.")
			}
		case "select":
			if !slices.Contains(q.Options, v) {
				f.fail(input, "Choose one of the options.")
			}
		case "checkbox":
			v = "yes"
		}
		f.details.Answers = append(f.details.Answers, Answer{Key: q.Key, Label: q.Label, Value: v})
	}
}

// readItem reads what the customer chose of one item, of which n can be ordered.
func (f *pageForm) readItem(p *payPage, it *PageItem, n int) {
	unit, qty := it.Amount, 0
	if it.chosen() {
		input := "amount_" + it.ID
		text := f.value(input, 20)
		if text == "" {
			if it.Required {
				f.fail(input, "Enter the amount you want to pay.")
			}
			return
		}
		l := &link{Currency: p.Currency, MinAmount: it.MinAmount, MaxAmount: it.MaxAmount}
		v, err := typedAmount(l, text, it.Amount)
		if err == nil {
			err = choiceAmount(l, v)
		}
		if err != nil {
			f.fail(input, err.Error())
			return
		}
		unit, qty = v, 1
		if n < 1 {
			f.fail(input, "This is sold out.")
			return
		}
	} else {
		input := "qty_" + it.ID
		switch text := f.value(input, 10); {
		case it.Required && it.MaxQuantity == 1:
			qty = 1
		case text != "":
			v, err := strconv.Atoi(text)
			if err != nil || v < 0 || v > it.MaxQuantity {
				f.fail(input, fmt.Sprintf("Enter a quantity up to %d.", it.MaxQuantity))
				return
			}
			qty = v
		}
		switch {
		case qty == 0 && it.Required:
			f.fail(input, "Enter a quantity.")
			return
		case qty == 0:
			return
		case n < 1:
			f.fail(input, "This is sold out.")
			return
		case qty > n:
			f.fail(input, fmt.Sprintf("Only %d left.", n))
			return
		}
	}
	// At most 100 of at most 10^15 each, of 20 items: no overflow.
	amount := unit * int64(qty)
	f.total += amount
	f.lines = append(f.lines, OrderLine{ItemID: it.ID, Name: it.Name, UnitAmount: unit, Quantity: qty, Amount: amount})
}

// handlePageOrder is POST /page/{slug}.
func (s *Service) handlePageOrder(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, held, err := s.pageBySlug(ctx, r.PathValue("slug"))
	if err != nil {
		return err
	}
	if err := r.ParseForm(); err != nil {
		return &pageError{status: http.StatusBadRequest, heading: "The form could not be read", message: "Please go back and try again."}
	}
	f := &pageForm{values: r.PostForm}
	if p.effectiveStatus(s.now()) != PageActive {
		return s.showPage(w, r, p, held, f)
	}
	f.read(p, held)
	if err := s.readCoupon(ctx, p, f, codeClient(r)); err != nil {
		return err
	}
	// "Apply" shows the discount; the customer continues with the button. It speaks only of the items
	// and the code: the details are not filled in yet.
	if f.values.Get("apply") != "" {
		for input := range f.errs {
			if input != "" && input != "coupon" && !strings.HasPrefix(input, "qty_") && !strings.HasPrefix(input, "amount_") {
				delete(f.errs, input)
			}
		}
	}
	if len(f.errs) > 0 || f.values.Get("apply") != "" {
		return s.showPage(w, r, p, held, f)
	}
	o, err := s.startPageSession(ctx, p, f)
	if err != nil {
		if ae, ok := apierr.As(err); ok && ae.Status() < 500 {
			f.fail("", "We could not start the payment. Check what you entered and try again.")
			s.log.Warn("payment page order refused", "payment_page_id", p.ID, "error", err)
			return s.showPage(w, r, p, held, f)
		}
		return err
	}
	s.setPageCookie(w, s.sessionPage(o.ID), o.ClientSecret, o.ExpiresAt.Sub(s.now()))
	redirectPage(w, r, o.URL)
	return nil
}

// readCoupon checks the discount code of a submitted form, if the page accepts codes. client is
// the buyer's address (codeClient) for the wrong-code budget.
func (s *Service) readCoupon(ctx context.Context, p *payPage, f *pageForm, client string) error {
	code := f.value("coupon", 40)
	if !p.AllowCoupons || code == "" {
		if f.values.Get("apply") != "" && p.AllowCoupons && f.errs["coupon"] == "" {
			f.fail("coupon", "Enter a discount code.")
		}
		return nil
	}
	guard := p.TenantID + "|" + p.Environment
	if !s.wrongCodes.reserve(guard, client, s.now()) {
		f.fail("coupon", "Too many wrong discount codes were tried. Try again in a few minutes, or order without a code.")
		return nil
	}
	c, _, err := s.couponByCode(ctx, p, code)
	var bad errCode
	if errors.As(err, &bad) {
		f.fail("coupon", string(bad)) // the reserved guess stays spent
		return nil
	}
	s.wrongCodes.refund(guard, client, s.now()) // a valid code (or a failure that told nothing)
	if err != nil {
		return err
	}
	if f.total <= 0 { // nothing chosen yet: the items say so
		return nil
	}
	// Nothing off (a small percentage of a small total) would still use up one of its redemptions.
	off := c.off(f.total)
	if off <= 0 || off >= f.total {
		f.fail("coupon", "This discount code cannot be used for this order.")
		return nil
	}
	f.coupon, f.off = c, off
	return nil
}

// startPageSession opens the checkout session of an order.
func (s *Service) startPageSession(ctx context.Context, p *payPage, f *pageForm) (*SessionObject, error) {
	ttl := pageSessionTTL
	if p.ExpiresAt != nil && p.ExpiresAt.Sub(s.now()) < ttl {
		ttl = max(p.ExpiresAt.Sub(s.now()), time.Minute)
	}
	var disc *OrderDiscount
	if f.coupon != nil {
		disc = &OrderDiscount{CouponID: f.coupon.ID, Code: f.coupon.Code, Amount: f.off}
	}
	cp := CreateSessionParams{Amount: f.total - f.off, Currency: p.Currency, OrderID: p.ID + "_" + ids.Random(10), AllowedMethods: p.AllowedMethods,
		ReturnURL: p.ReturnURL, Description: strings.ToValidUTF8(truncate(p.Title, maxDescription), ""), ExpiresIn: int(ttl / time.Second),
		Metadata: p.sessionMetadata(), Transfers: p.orderPlan(f.lines, f.total, f.off), paymentPageID: p.ID,
		withSession: func(ctx context.Context, tx db.Tx, cs *session) error {
			return s.insertOrder(ctx, tx, p, cs, f.lines, f.details, disc)
		}}
	if d := f.details; d.Name != "" || d.Email != "" || d.Phone != "" {
		cp.Customer = &CustomerInput{Name: d.Name, Email: d.Email, Phone: d.Phone}
	}
	if p.ThemeColor != "" {
		cp.UI = &UI{Theme: &Theme{PrimaryColor: p.ThemeColor}}
	}
	return s.CreateSession(ctx, p.scope(), cp)
}

// showPage renders a payment page.
func (s *Service) showPage(w http.ResponseWriter, r *http.Request, p *payPage, held map[string]int64, f *pageForm) error {
	t, err := s.tenants.Get(r.Context(), p.TenantID)
	if err != nil {
		return err
	}
	v := s.newView(t, "", p.Environment)
	v.State, v.Heading, v.Title = "page", p.Title, p.Title
	if v.Merchant != "" {
		v.Title = p.Title + " - " + v.Merchant
	}
	v.PrimaryColor = p.ThemeColor
	v.FormAction = s.basePath() + "/page/" + p.Slug
	v.Root = rootData{Kind: "page"}
	fv := &formView{Currency: p.Currency, Button: p.ButtonText}
	if fv.Button == "" {
		fv.Button = "Continue to payment"
	}
	fv.Exponent, _ = sdk.CurrencyExponent(p.Currency)
	for _, para := range strings.Split(strings.ReplaceAll(p.Description, "\r\n", "\n"), "\n") {
		if para = strings.TrimSpace(para); para != "" {
			fv.Paragraphs = append(fv.Paragraphs, para)
		}
	}
	v.Page = fv
	open := false
	for _, it := range p.Items {
		x := f.item(p, it, left(it, held))
		if x.SoldOut && it.Required {
			fv.Closed = it.Name + " is sold out."
		}
		open = open || !x.SoldOut
		fv.Items = append(fv.Items, x)
	}
	fv.One = len(p.Items) == 1 && !p.Items[0].chosen() && p.Items[0].MaxQuantity == 1
	switch st := p.effectiveStatus(s.now()); {
	case st == PageExpired:
		fv.Closed = "This page has closed."
	case st != PageActive:
		fv.Closed = v.MerchantOr + " is not taking payments on this page now."
	case !open:
		fv.Closed = "Everything on this page is sold out."
	}
	if fv.Closed != "" {
		v.status = http.StatusGone
		s.renderPage(w, v)
		return nil
	}
	fv.Asks = f.asks(p)
	if p.AllowCoupons {
		c := &couponView{Value: f.values.Get("coupon"), Error: f.errs["coupon"]}
		if f.coupon != nil {
			c.Applied, c.Label, c.Off = f.coupon.Code, "Discount ("+f.coupon.Code+")", "−"+formatAmount(f.off, p.Currency)
			if f.coupon.PercentOff != nil {
				c.PercentOff = *f.coupon.PercentOff
			} else {
				c.AmountOff = *f.coupon.AmountOff
			}
		}
		fv.Coupon = c
	}
	if len(f.errs) > 0 {
		v.status = http.StatusUnprocessableEntity
		if v.Alert = f.errs[""]; v.Alert == "" {
			v.Alert = "Please check the details marked below."
		}
	}
	s.renderPage(w, v)
	return nil
}

func (f *pageForm) item(p *payPage, it *PageItem, n int) itemView {
	x := itemView{ID: it.ID, Name: it.Name, Description: it.Description, Price: formatAmount(it.Amount, p.Currency), Choice: it.chosen(),
		Required: it.Required, Max: n, SoldOut: n < 1}
	if x.Choice {
		l := &link{Currency: p.Currency, MinAmount: it.MinAmount, MaxAmount: it.MaxAmount}
		x.Help, x.Error = amountHelp(l), f.errs["amount_"+it.ID]
		if x.Amount = f.values.Get("amount_" + it.ID); f.first && it.Required {
			x.Amount, _ = sdk.FormatDecimal(it.Amount, p.Currency)
		}
		return x
	}
	x.Minor, x.Error = it.Amount, f.errs["qty_"+it.ID]
	if it.Required {
		x.Min = 1
	}
	if x.Quantity = f.values.Get("qty_" + it.ID); f.first {
		x.Quantity = strconv.Itoa(x.Min)
	}
	if it.Stock != nil && n > 0 && n < min(showStockBelow, it.MaxQuantity+1) && int64(n) < int64(it.MaxQuantity) {
		x.Help = fmt.Sprintf("Only %d left.", n)
	}
	return x
}

// amountHelp says within which bounds the customer may choose the amount.
func amountHelp(l *link) string {
	switch {
	case l.MinAmount != nil && l.MaxAmount != nil:
		return "Between " + formatAmount(*l.MinAmount, l.Currency) + " and " + formatAmount(*l.MaxAmount, l.Currency) + "."
	case l.MinAmount != nil:
		return "At least " + formatAmount(*l.MinAmount, l.Currency) + "."
	case l.MaxAmount != nil:
		return "At most " + formatAmount(*l.MaxAmount, l.Currency) + "."
	}
	return ""
}

func (f *pageForm) asks(p *payPage) []askView {
	var out []askView
	for _, a := range contactAsks {
		if ask := a.of(p.Collect); ask != askOff {
			out = append(out, askView{Name: a.name, Label: a.label, Type: a.typ, Value: f.values.Get(a.name), Error: f.errs[a.name],
				Autocomplete: a.autocomplete, Required: ask == askRequired, MaxLength: a.atMost})
		}
	}
	for _, q := range p.Fields {
		input := "f_" + q.Key
		x := askView{Name: input, Label: q.Label, Type: q.Type, Value: f.values.Get(input), Error: f.errs[input], Required: q.Required,
			Autocomplete: "off", MaxLength: fieldMax(q.Type)}
		for _, o := range q.Options {
			x.Options = append(x.Options, choice{Value: o, Label: o, Checked: o == x.Value})
		}
		out = append(out, x)
	}
	return out
}

// pageThanks adds the page's own message to the result of a paid order.
func (s *Service) pageThanks(ctx context.Context, cs *session, v *pageView) error {
	var msg string
	err := s.db.TenantRead(ctx, cs.scope(), func(tx db.Tx) error {
		return db.NotFound(tx.QueryRow(ctx, `SELECT coalesce(success_message,'') FROM payment_pages WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			cs.PaymentPageID, cs.TenantID, cs.Environment).Scan(&msg))
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil
	}
	if msg != "" {
		v.Message += " " + msg
	}
	return err
}
