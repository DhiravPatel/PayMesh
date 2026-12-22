import { lazy, Suspense, useEffect } from 'react';
import type { ReactNode } from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { BrowserRouter, Navigate, Route, Routes, useLocation, useNavigate } from 'react-router-dom';
import { isApiError } from './api/errors';
import { SessionProvider, useSession } from './lib/session';
import { SignInAgain } from './components/SignInAgain';
import { ToastProvider, useToast } from './components/Toasts';
import { ReauthProvider } from './components/Reauth';
import { ErrorState, Loading } from './components/States';
import { AppShell } from './layout/AppShell';

const Login = lazy(() => import('./pages/Login'));
const AcceptInvite = lazy(() => import('./pages/AcceptInvite'));
const ForgotPassword = lazy(() => import('./pages/ForgotPassword'));
const ResetPassword = lazy(() => import('./pages/ResetPassword'));
const PasswordChangeGate = lazy(() => import('./pages/Gates').then((m) => ({ default: m.PasswordChangeGate })));
const MfaGate = lazy(() => import('./pages/Gates').then((m) => ({ default: m.MfaGate })));
const Home = lazy(() => import('./pages/Home'));
const PaymentsList = lazy(() => import('./pages/payments/PaymentsList'));
const PaymentDetail = lazy(() => import('./pages/payments/PaymentDetail'));
const RefundsList = lazy(() => import('./pages/refunds/RefundsList'));
const RefundDetail = lazy(() => import('./pages/refunds/RefundDetail'));
const InvoicesList = lazy(() => import('./pages/invoices/InvoicesList'));
const InvoiceDetail = lazy(() => import('./pages/invoices/InvoiceDetail'));
const PaymentLinksList = lazy(() => import('./pages/links/PaymentLinksList'));
const PaymentLinkDetail = lazy(() => import('./pages/links/PaymentLinkDetail'));
const PaymentPagesList = lazy(() => import('./pages/paymentpages/PaymentPagesList'));
const PaymentPageEditor = lazy(() => import('./pages/paymentpages/PaymentPageEditor'));
const PaymentPageDetail = lazy(() => import('./pages/paymentpages/PaymentPageDetail'));
const QRCodesList = lazy(() => import('./pages/qrcodes/QRCodesList'));
const NewQRCode = lazy(() => import('./pages/qrcodes/NewQRCode'));
const QRCodeDetail = lazy(() => import('./pages/qrcodes/QRCodeDetail'));
const VirtualAccountsList = lazy(() => import('./pages/vaccounts/VirtualAccountsList'));
const NewVirtualAccount = lazy(() => import('./pages/vaccounts/NewVirtualAccount'));
const VirtualAccountDetail = lazy(() => import('./pages/vaccounts/VirtualAccountDetail'));
const TransfersList = lazy(() => import('./pages/transfers/TransfersList'));
const TransferDetail = lazy(() => import('./pages/transfers/TransferDetail'));
const RecipientsList = lazy(() => import('./pages/transfers/RecipientsList'));
const TransferStatements = lazy(() => import('./pages/transfers/TransferStatements'));
const NewRecipient = lazy(() => import('./pages/transfers/NewRecipient'));
const RecipientDetail = lazy(() => import('./pages/transfers/RecipientDetail'));
const BatchesList = lazy(() => import('./pages/batches/BatchesList'));
const NewBatch = lazy(() => import('./pages/batches/NewBatch'));
const BatchDetail = lazy(() => import('./pages/batches/BatchDetail'));
const AlertsPage = lazy(() => import('./pages/alerts/AlertsPage'));
const GoLivePage = lazy(() => import('./pages/golive/GoLivePage'));
const DisputesList = lazy(() => import('./pages/disputes/DisputesList'));
const DisputeDetail = lazy(() => import('./pages/disputes/DisputeDetail'));
const CustomersList = lazy(() => import('./pages/customers/CustomersList'));
const CustomerDetail = lazy(() => import('./pages/customers/CustomerDetail'));
const MandatesList = lazy(() => import('./pages/mandates/MandatesList'));
const MandateDetail = lazy(() => import('./pages/mandates/MandateDetail'));
const SubscriptionsList = lazy(() => import('./pages/subscriptions/SubscriptionsList'));
const SubscriptionDetail = lazy(() => import('./pages/subscriptions/SubscriptionDetail'));
const PlansList = lazy(() => import('./pages/subscriptions/PlansList'));
const CouponsList = lazy(() => import('./pages/subscriptions/CouponsList'));
const Revenue = lazy(() => import('./pages/subscriptions/Revenue'));
const ConnectionsList = lazy(() => import('./pages/providers/ConnectionsList'));
const AddConnectionWizard = lazy(() => import('./pages/providers/AddConnectionWizard'));
const ConnectionDetail = lazy(() => import('./pages/providers/ConnectionDetail'));
const PoliciesList = lazy(() => import('./pages/routing/PoliciesList'));
const PolicyEditorPage = lazy(() => import('./pages/routing/PolicyEditorPage'));
const DecisionLog = lazy(() => import('./pages/routing/DecisionLog'));
const RiskPage = lazy(() => import('./pages/risk/RiskPage'));
const WebhooksList = lazy(() => import('./pages/webhooks/WebhooksList'));
const WebhookDetail = lazy(() => import('./pages/webhooks/WebhookDetail'));
const CustomerMessagesPage = lazy(() => import('./pages/messages/CustomerMessagesPage'));
const PayoutsPage = lazy(() => import('./pages/payouts/PayoutsPage'));
const PayoutDetail = lazy(() => import('./pages/payouts/PayoutDetail'));
const ReconRunsList = lazy(() => import('./pages/reconciliation/ReconRunsList'));
const ReconRunDetail = lazy(() => import('./pages/reconciliation/ReconRunDetail'));
const AnalyticsPage = lazy(() => import('./pages/analytics/AnalyticsPage'));
const ReportsList = lazy(() => import('./pages/reports/ReportsList'));
const ReportEditor = lazy(() => import('./pages/reports/ReportEditor'));
const ReportDetail = lazy(() => import('./pages/reports/ReportDetail'));
const DevelopersPage = lazy(() => import('./pages/developers/DevelopersPage'));
const EventDetail = lazy(() => import('./pages/developers/EventDetail'));
const SettingsPage = lazy(() => import('./pages/settings/SettingsPage'));
const NotFound = lazy(() => import('./pages/NotFound'));

export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        staleTime: 15_000,
        refetchOnWindowFocus: false,
        retry: (count, err) => {
          if (isApiError(err) && err.status > 0 && err.status < 500 && err.status !== 429) return false;
          return count < 2;
        },
      },
      mutations: { retry: false },
    },
  });
}

function RequireAuth({ children }: { children: ReactNode }) {
  const { status } = useSession();
  const location = useLocation();
  if (status !== 'authenticated') {
    return <Navigate to="/login" replace state={{ from: location.pathname + location.search }} />;
  }
  return <>{children}</>;
}

/**
 * The signed-in app. While the session must pass a gate (choose a new password, then set up
 * two-step verification) the gate screen replaces the dashboard on every route.
 */
function AuthedShell() {
  const { user, passwordChangeRequired, mfaEnrollmentRequired } = useSession();
  return (
    <RequireAuth>
      <LinkedPlace>
        <ReauthProvider key={user?.id}>
          {passwordChangeRequired ? <PasswordChangeGate /> : mfaEnrollmentRequired ? <MfaGate /> : <AppShell />}
        </ReauthProvider>
      </LinkedPlace>
      <SignInAgain />
    </RequireAuth>
  );
}

/** Links in alerts say where their object is (?mode=live&account=ten_…): go there before the page asks for it. */
function LinkedPlace({ children }: { children: ReactNode }) {
  const { memberships, switchTenant, setEnvironment } = useSession();
  const navigate = useNavigate();
  const toast = useToast();
  const { pathname, search } = useLocation();
  const params = new URLSearchParams(search);
  const [mode, account] = [params.get('mode'), params.get('account')];
  const linked = mode !== null || account !== null;
  useEffect(() => {
    if (!linked) return;
    if (account && !memberships.some((m) => m.tenant_id === account)) toast.error('This link belongs to an account you are not a member of.');
    else if (account) switchTenant(account);
    if (mode === 'live' || mode === 'test') setEnvironment(mode);
    const rest = new URLSearchParams(search);
    rest.delete('mode');
    rest.delete('account');
    navigate({ pathname, search: rest.toString() }, { replace: true });
  }, [linked, mode, account, memberships, switchTenant, setEnvironment, navigate, toast, pathname, search]);
  return linked ? <Loading /> : children;
}

export function AppRoutes() {
  const { status, loadError, retryLoad } = useSession();
  if (status === 'loading') return <Loading label="Loading your session…" />;
  if (status === 'error') {
    return (
      <main className="centered">
        <ErrorState title="Could not reach PayMesh" error={new Error(loadError ?? 'Unknown error')} onRetry={retryLoad} />
      </main>
    );
  }
  return (
    <Suspense fallback={<Loading label="Loading page…" />}>
      <Routes>
        <Route path="/login" element={<Login />} />
        <Route path="/accept-invite" element={<AcceptInvite />} />
        <Route path="/forgot-password" element={<ForgotPassword />} />
        <Route path="/reset-password" element={<ResetPassword />} />
        <Route element={<AuthedShell />}>
          <Route index element={<Home />} />
          <Route path="go-live" element={<GoLivePage />} />
          <Route path="payments" element={<PaymentsList />} />
          <Route path="payments/:id" element={<PaymentDetail />} />
          <Route path="payment-links" element={<PaymentLinksList />} />
          <Route path="payment-links/:id" element={<PaymentLinkDetail />} />
          <Route path="payment-pages" element={<PaymentPagesList />} />
          <Route path="payment-pages/new" element={<PaymentPageEditor />} />
          <Route path="payment-pages/:id" element={<PaymentPageDetail />} />
          <Route path="payment-pages/:id/edit" element={<PaymentPageEditor />} />
          <Route path="qr-codes" element={<QRCodesList />} />
          <Route path="qr-codes/new" element={<NewQRCode />} />
          <Route path="qr-codes/:id" element={<QRCodeDetail />} />
          <Route path="virtual-accounts" element={<VirtualAccountsList />} />
          <Route path="virtual-accounts/new" element={<NewVirtualAccount />} />
          <Route path="virtual-accounts/:id" element={<VirtualAccountDetail />} />
          <Route path="transfers" element={<TransfersList />} />
          <Route path="transfers/recipients" element={<RecipientsList />} />
          <Route path="transfers/recipients/new" element={<NewRecipient />} />
          <Route path="transfers/recipients/:id" element={<RecipientDetail />} />
          <Route path="transfers/statements" element={<TransferStatements />} />
          <Route path="transfers/:id" element={<TransferDetail />} />
          <Route path="batches" element={<BatchesList />} />
          <Route path="batches/new" element={<NewBatch />} />
          <Route path="batches/:id" element={<BatchDetail />} />
          <Route path="refunds" element={<RefundsList />} />
          <Route path="refunds/:id" element={<RefundDetail />} />
          <Route path="invoices" element={<InvoicesList />} />
          <Route path="invoices/:id" element={<InvoiceDetail />} />
          <Route path="disputes" element={<DisputesList />} />
          <Route path="disputes/:id" element={<DisputeDetail />} />
          <Route path="customers" element={<CustomersList />} />
          <Route path="customers/:id" element={<CustomerDetail />} />
          <Route path="subscriptions" element={<SubscriptionsList />} />
          <Route path="subscriptions/plans" element={<PlansList />} />
          <Route path="subscriptions/coupons" element={<CouponsList />} />
          <Route path="subscriptions/revenue" element={<Revenue />} />
          <Route path="subscriptions/:id" element={<SubscriptionDetail />} />
          <Route path="mandates" element={<MandatesList />} />
          <Route path="mandates/:id" element={<MandateDetail />} />
          <Route path="providers" element={<ConnectionsList />} />
          <Route path="providers/new" element={<AddConnectionWizard />} />
          <Route path="providers/:id" element={<ConnectionDetail />} />
          <Route path="routing" element={<PoliciesList />} />
          <Route path="routing/decisions" element={<DecisionLog />} />
          <Route path="routing/new" element={<PolicyEditorPage />} />
          <Route path="routing/:id" element={<PolicyEditorPage />} />
          <Route path="risk" element={<RiskPage />} />
          <Route path="alerts" element={<AlertsPage />} />
          <Route path="webhooks" element={<WebhooksList />} />
          <Route path="webhooks/:id" element={<WebhookDetail />} />
          <Route path="customer-messages" element={<CustomerMessagesPage />} />
          <Route path="payouts" element={<PayoutsPage />} />
          <Route path="payouts/:id" element={<PayoutDetail />} />
          <Route path="reconciliation" element={<ReconRunsList />} />
          <Route path="reconciliation/:id" element={<ReconRunDetail />} />
          <Route path="analytics" element={<AnalyticsPage />} />
          <Route path="reports" element={<ReportsList />} />
          <Route path="reports/new" element={<ReportEditor />} />
          {/* The e-mail of an export report links to /dashboard/reports/{schedule id}. */}
          <Route path="reports/:id" element={<ReportDetail />} />
          <Route path="reports/:id/edit" element={<ReportEditor />} />
          <Route path="developers" element={<Navigate to="/developers/api-keys" replace />} />
          <Route path="developers/events/:id" element={<EventDetail />} />
          <Route path="developers/:tab" element={<DevelopersPage />} />
          <Route path="settings" element={<Navigate to="/settings/tenant" replace />} />
          <Route path="settings/:tab" element={<SettingsPage />} />
          <Route path="*" element={<NotFound />} />
        </Route>
      </Routes>
    </Suspense>
  );
}

export function Providers({ client, children }: { client: QueryClient; children: ReactNode }) {
  return (
    <QueryClientProvider client={client}>
      <ToastProvider>
        <SessionProvider>{children}</SessionProvider>
      </ToastProvider>
    </QueryClientProvider>
  );
}

export function App({ client }: { client: QueryClient }) {
  return (
    <Providers client={client}>
      <BrowserRouter basename="/dashboard">
        <AppRoutes />
      </BrowserRouter>
    </Providers>
  );
}
