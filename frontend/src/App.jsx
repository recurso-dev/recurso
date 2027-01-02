import ErrorBoundary from './components/ErrorBoundary'
import { Routes, Route, Navigate, Outlet, useLocation } from 'react-router'
import { lazy, Suspense } from 'react'
import Login from './pages/Login'
import DashboardLayout from "./components/layout/DashboardLayout"
import { useAuth } from './auth/AuthProvider'

// Customer Portal Pages

// Quotes

// Checkout (public)

// Smart Dunning

// Finance

// Settings

// Multi-tenant + tax + GenAI

const Dashboard = lazy(() => import('./pages/Dashboard'))
// The signed-out marketing page is only ever rendered for anonymous visitors at
// "/" (PrivateRoute below, inside the same Suspense boundary), so signed-in
// dashboard loads never pay for its copy and icons.
const Landing = lazy(() => import('./pages/Landing'))
// Route-level code splitting: every page beyond the login critical path
// loads on demand, so the entry chunk stays small and Tremor/recharts land in
// route chunks. All pages are default exports, which lazy() consumes directly.
const Customers = lazy(() => import('./pages/Customers'))
const CustomerPage = lazy(() => import('./pages/CustomerPage'))
const SubscriptionPage = lazy(() => import('./pages/SubscriptionPage'))
const InvoicePage = lazy(() => import('./pages/InvoicePage'))
const CreateCustomer = lazy(() => import('./pages/CreateCustomer'))
const Plans = lazy(() => import('./pages/Plans'))
const PlanPage = lazy(() => import('./pages/PlanPage'))
const CreatePlan = lazy(() => import('./pages/CreatePlan'))
const Register = lazy(() => import('./pages/Register'))
const ForgotPassword = lazy(() => import('./pages/ForgotPassword'))
const ResetPassword = lazy(() => import('./pages/ResetPassword'))
const VerifyEmail = lazy(() => import('./pages/VerifyEmail'))
const AcceptInvite = lazy(() => import('./pages/AcceptInvite'))
const Security = lazy(() => import('./pages/Security'))
const NotFound = lazy(() => import("./pages/NotFound"));
const Subscriptions = lazy(() => import('./pages/Subscriptions'))
const CreateSubscription = lazy(() => import('./pages/CreateSubscription'))
const Invoices = lazy(() => import('./pages/Invoices'))
const Coupons = lazy(() => import('./pages/Coupons'))
const CouponPage = lazy(() => import('./pages/CouponPage'))
const Metering = lazy(() => import('./pages/Metering'))
const MeterPage = lazy(() => import('./pages/MeterPage'))
const Wallets = lazy(() => import('./pages/Wallets'))
const WalletPage = lazy(() => import('./pages/WalletPage'))
const AuditLog = lazy(() => import('./pages/AuditLog'))
const Events = lazy(() => import('./pages/Events'))
const CreateCoupon = lazy(() => import('./pages/CreateCoupon'))
const Usage = lazy(() => import('./pages/Usage'))
const Developers = lazy(() => import('./pages/Developers'))
const Integrations = lazy(() => import('./pages/Integrations'))
const Ledger = lazy(() => import('./pages/Ledger'))
const AccountPage = lazy(() => import('./pages/AccountPage'))
const JournalEntryPage = lazy(() => import('./pages/JournalEntryPage'))
const CreditNotes = lazy(() => import('./pages/CreditNotes'))
const CreditNotePage = lazy(() => import('./pages/CreditNotePage'))
const CreateCreditNote = lazy(() => import('./pages/CreateCreditNote'))
const Settings = lazy(() => import('./pages/Settings'))
const SettingsLayout = lazy(() => import('./components/settings/SettingsLayout'))
const Team = lazy(() => import('./pages/Team'))
const Notifications = lazy(() => import('./pages/Notifications'))
const Profile = lazy(() => import('./pages/Profile'))
const Referrals = lazy(() => import('./pages/Referrals'))
const Gifts = lazy(() => import('./pages/Gifts'))
const PortalLogin = lazy(() => import('./pages/portal/PortalLogin'))
const PortalDashboard = lazy(() => import('./pages/portal/PortalDashboard'))
const PortalVerify = lazy(() => import('./pages/portal/PortalVerify'))
const PortalRedeem = lazy(() => import('./pages/portal/PortalRedeem'))
const Quotes = lazy(() => import('./pages/Quotes'))
const QuotePage = lazy(() => import('./pages/QuotePage'))
const CreateQuote = lazy(() => import('./pages/CreateQuote'))
const Checkout = lazy(() => import('./pages/Checkout'))
const DunningDashboard = lazy(() => import('./pages/DunningDashboard'))
const DunningCampaigns = lazy(() => import('./pages/DunningCampaigns'))
const DunningCampaignPage = lazy(() => import('./pages/DunningCampaignPage'))
const Collections = lazy(() => import('./pages/Collections'))
const CancelFlows = lazy(() => import('./pages/CancelFlows'))
const CancelFlowPage = lazy(() => import('./pages/CancelFlowPage'))
const Churn = lazy(() => import('./pages/Churn'))
const Mandates = lazy(() => import('./pages/Mandates'))
const Disputes = lazy(() => import('./pages/Disputes'))
const DisputePage = lazy(() => import('./pages/DisputePage'))
const OfflinePayments = lazy(() => import('./pages/OfflinePayments'))
const Payments = lazy(() => import('./pages/Payments'))
const PaymentPage = lazy(() => import('./pages/PaymentPage'))
const FinanceReconciliation = lazy(() => import('./pages/FinanceReconciliation'))
const ReconciliationRunPage = lazy(() => import('./pages/ReconciliationRunPage'))
const MonthEndClose = lazy(() => import('./pages/MonthEndClose'))
const RevenueRecognition = lazy(() => import('./pages/RevenueRecognition'))
const RevenueWaterfall = lazy(() => import('./pages/RevenueWaterfall'))
const TrialBalance = lazy(() => import('./pages/TrialBalance'))
const MRRWaterfall = lazy(() => import('./pages/MRRWaterfall'))
const InvoiceAging = lazy(() => import('./pages/InvoiceAging'))
const Entities = lazy(() => import('./pages/Entities'))
const UnitEconomics = lazy(() => import('./pages/UnitEconomics'))
const ExecutiveSummary = lazy(() => import('./pages/ExecutiveSummary'))
const RevenueByPlan = lazy(() => import('./pages/RevenueByPlan'))
const RevenueByGeography = lazy(() => import('./pages/RevenueByGeography'))
const IRPSettings = lazy(() => import('./pages/settings/IRPSettings'))
const GSTSettings = lazy(() => import('./pages/settings/GSTSettings'))
const TaxNexusSettings = lazy(() => import('./pages/settings/TaxNexusSettings'))
const EUEInvoiceSettings = lazy(() => import('./pages/settings/EUEInvoiceSettings'))
const USTaxSettings = lazy(() => import('./pages/settings/USTaxSettings'))
const InvoiceBranding = lazy(() => import('./pages/settings/InvoiceBranding'))
const MCPSettings = lazy(() => import('./pages/settings/MCPSettings'))
const EntitiesSettings = lazy(() => import('./pages/settings/EntitiesSettings'))
const ImportData = lazy(() => import('./pages/ImportData'))
const BillingSettings = lazy(() => import('./pages/settings/BillingSettings'))
const Organizations = lazy(() => import('./pages/Organizations'))
const GSTReturns = lazy(() => import('./pages/GSTReturns'))
const AskAnalytics = lazy(() => import('./pages/AskAnalytics'))
// Founder/operator view — cross-tenant, gated by FOUNDER_TOKEN (not the tenant
// session), so it lives OUTSIDE the tenant dashboard shell + PrivateRoute.
const Platform = lazy(() => import('./pages/Platform'))

const PageFallback = () => (
    <div className="flex h-full min-h-[40vh] w-full items-center justify-center">
        <div className="h-8 w-8 animate-spin rounded-full border-2 border-primary border-t-transparent"></div>
    </div>
)

const PrivateRoute = () => {
    const { isAuthenticated, loading } = useAuth();
    const location = useLocation();

    if (loading) {
        return (
            <div className="flex h-screen w-full items-center justify-center bg-muted">
                <div className="h-8 w-8 animate-spin rounded-full border-2 border-primary border-t-transparent"></div>
            </div>
        )
    }

    if (isAuthenticated) return <Outlet />;
    // Signed-out visitors see the marketing landing at the app root ("/"); every
    // other protected route sends them to sign in (preserving where they came from).
    if (location.pathname === "/") return <Landing />;
    return <Navigate to="/login" replace state={{ from: location }} />;
};

function App() {
    const { isAuthenticated } = useAuth();

    return (
        <div className="min-h-screen bg-background">
            <ErrorBoundary>
                <Suspense fallback={<PageFallback />}>
                <Routes>
                    <Route path="/login" element={!isAuthenticated ? <Login /> : <Navigate to="/" />} />
                    <Route path="/register" element={!isAuthenticated ? <Register /> : <Navigate to="/" />} /> {/* Added Register Route */}
                    <Route path="/forgot-password" element={!isAuthenticated ? <ForgotPassword /> : <Navigate to="/" />} />
                    <Route path="/reset-password" element={<ResetPassword />} />
                    <Route path="/verify-email" element={<VerifyEmail />} />
                    <Route path="/accept-invite" element={<AcceptInvite />} />

                    {/* Founder/operator view (public route; self-gates on a FOUNDER_TOKEN) */}
                    <Route path="/platform" element={<Platform />} />

                    {/* Hosted Checkout (public) */}
                    <Route path="/checkout/:id" element={<Checkout />} />

                    {/* Customer Portal Routes (public) */}
                    <Route path="/portal/login" element={<PortalLogin />} />
                    <Route path="/portal/verify" element={<PortalVerify />} />
                    <Route path="/portal/dashboard" element={<PortalDashboard />} />
                    <Route path="/portal/redeem" element={<PortalRedeem />} />

                    {/* Protected Routes */}
                    <Route element={<PrivateRoute />}>
                        <Route element={<DashboardLayout />}>
                            <Route path="/" element={<Dashboard />} />
                            <Route path="/customers" element={<Customers />} />
                            <Route path="/customers/new" element={<CreateCustomer />} />
                            <Route path="/customers/:id" element={<CustomerPage />} />
                            <Route path="/plans" element={<Plans />} />
                            <Route path="/plans/new" element={<CreatePlan />} />
                            <Route path="/plans/:id" element={<PlanPage />} />
                            <Route path="/subscriptions" element={<Subscriptions />} />
                            <Route path="/subscriptions/new" element={<CreateSubscription />} />
                            <Route path="/subscriptions/:id" element={<SubscriptionPage />} />
                            <Route path="/invoices" element={<Invoices />} />
                            <Route path="/invoices/:id" element={<InvoicePage />} />
                            <Route path="/products" element={<Navigate to="/plans" replace />} />
                            <Route path="/coupons" element={<Coupons />} />
                            <Route path="/coupons/new" element={<CreateCoupon />} />
                            <Route path="/coupons/:id" element={<CouponPage />} />
                            <Route path="/usage" element={<Usage />} />
                            <Route path="/developers" element={<Developers />} />
                            <Route path="/integrations" element={<Integrations />} />
                            <Route path="/ledger" element={<Ledger />} />
                            <Route path="/ledger/accounts/:id" element={<AccountPage />} />
                            <Route path="/ledger/transactions/:id" element={<JournalEntryPage />} />
                            <Route path="/metering" element={<Metering />} />
                            <Route path="/billable-metrics/:id" element={<MeterPage />} />
                            <Route path="/wallets" element={<Wallets />} />
                            <Route path="/wallets/:id" element={<WalletPage />} />
                            <Route path="/audit-log" element={<AuditLog />} />
                            <Route path="/events" element={<Events />} />
                            <Route path="/finance/reconciliation" element={<FinanceReconciliation />} />
                            <Route path="/finance/reconciliation/runs/:id" element={<ReconciliationRunPage />} />
                            <Route path="/finance/close" element={<MonthEndClose />} />
                            <Route path="/finance/trial-balance" element={<TrialBalance />} />
                            <Route path="/finance/revenue-recognition" element={<RevenueRecognition />} />
                            <Route path="/finance/revenue-waterfall" element={<RevenueWaterfall />} />
                            <Route path="/finance/mrr-waterfall" element={<MRRWaterfall />} />
                            <Route path="/finance/invoice-aging" element={<InvoiceAging />} />
                            <Route path="/finance/entities" element={<Entities />} />
                            <Route path="/finance/unit-economics" element={<UnitEconomics />} />
                            <Route path="/overview" element={<ExecutiveSummary />} />
                            <Route path="/finance/revenue-by-plan" element={<RevenueByPlan />} />
                            <Route path="/finance/revenue-by-geography" element={<RevenueByGeography />} />
                            <Route path="/credit-notes" element={<CreditNotes />} />
                            <Route path="/credit-notes/new" element={<CreateCreditNote />} />
                            <Route path="/credit-notes/:id" element={<CreditNotePage />} />
                            <Route path="/quotes" element={<Quotes />} />
                            <Route path="/quotes/new" element={<CreateQuote />} />
                            <Route path="/quotes/:id/edit" element={<CreateQuote />} />
                            <Route path="/quotes/:id" element={<QuotePage />} />
                            <Route path="/settings" element={<SettingsLayout />}>
                              <Route index element={<Settings />} />
                              <Route path="irp" element={<IRPSettings />} />
                              <Route path="eu-einvoice" element={<EUEInvoiceSettings />} />
                              <Route path="gst" element={<GSTSettings />} />
                              <Route path="tax-nexus" element={<TaxNexusSettings />} />
                              <Route path="tax-us" element={<USTaxSettings />} />
                              <Route path="invoice-branding" element={<InvoiceBranding />} />
                              <Route path="mcp" element={<MCPSettings />} />
                              <Route path="entities" element={<EntitiesSettings />} />
                              <Route path="import" element={<ImportData />} />
                              <Route path="import-stripe" element={<Navigate to="/settings/import" replace />} />
                              <Route path="billing" element={<BillingSettings />} />
                            </Route>
                            {/* Settings-family pages outside /settings/* keep their URLs
                                but render inside the settings sub-nav (path-less layout
                                route) — clicking "Security" no longer destroys context. */}
                            <Route element={<SettingsLayout />}>
                              <Route path="/security" element={<Security />} />
                              <Route path="/team" element={<Team />} />
                            </Route>
                            <Route path="/notifications" element={<Notifications />} />
                            <Route path="/profile" element={<Profile />} />
                            <Route path="/referrals" element={<Referrals />} />
                            <Route path="/gifts" element={<Gifts />} />
                            <Route path="/dunning" element={<DunningDashboard />} />
                            <Route path="/dunning/campaigns" element={<DunningCampaigns />} />
                            <Route path="/dunning/campaigns/:id" element={<DunningCampaignPage />} />
                            <Route path="/collections" element={<Collections />} />
                            <Route path="/cancel-flows" element={<CancelFlows />} />
                            <Route path="/cancel-flows/:id" element={<CancelFlowPage />} />
                            <Route path="/churn" element={<Churn />} />
                            <Route path="/mandates" element={<Mandates />} />
                            <Route path="/disputes" element={<Disputes />} />
                            <Route path="/disputes/:id" element={<DisputePage />} />
                            <Route path="/payments" element={<Payments />} />
                            <Route path="/payments/offline" element={<OfflinePayments />} />
                            <Route path="/offline-payments" element={<Navigate to="/payments/offline" replace />} />
                            <Route path="/payments/:id" element={<PaymentPage />} />
                            <Route path="/organizations" element={<Organizations />} />
                            <Route path="/finance/gst-returns" element={<GSTReturns />} />
                            <Route path="/ask" element={<AskAnalytics />} />
                            {/* Authed 404 renders inside the shell so the nav
                                stays available. */}
                            <Route path="*" element={<NotFound />} />
                        </Route>
                    </Route>

                    {/* A real 404 — the silent redirect hid broken links. */}
                    <Route path="*" element={<NotFound />} />
                </Routes>
                </Suspense>
            </ErrorBoundary>
        </div>
    );
}

export default App
