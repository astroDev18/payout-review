import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { BrowserRouter, Route, Routes } from 'react-router'
import { AppShell } from '@/components/app-shell'
import { TooltipProvider } from '@/components/ui/tooltip'
import { AccountActionsPage, AccountActionView, WriteBackFailurePage } from '@/pages/account-actions'
import { DocumentRequestView, DocumentsPage, DocumentTaskPage } from '@/pages/documents'
import { TradeReviewsPage, TradeReviewView, TradeRulesPage } from '@/pages/trades'
import { AgentPage } from '@/pages/agent'
import { AlertIntakePage, AlertSeverityPage, AlertsPage } from '@/pages/alerts'
import { AuditPage } from '@/pages/audit'
import { BacktestPage } from '@/pages/backtest'
import { CasePage } from '@/pages/case-detail'
import { CustomerPage } from '@/pages/customer'
import { ProceduresPage } from '@/pages/procedures'
import { ProcessorsPage } from '@/pages/processors'
import { QueuePage } from '@/pages/queue'
import { RulesPage } from '@/pages/rules'
import { AccountsPage } from '@/pages/accounts'
import { IntegrationsPage } from '@/pages/integrations'
import { SignInPage } from '@/pages/sign-in'
import { loadAuthMode, signedIn } from '@/api/client'
import { startTourFromUrl } from '@/components/tour'
import './index.css'

// Lists refresh when the window regains focus, so a colleague's claim shows up without a reload.
const queryClient = new QueryClient({ defaultOptions: { queries: { staleTime: 10_000, retry: 1 } } })

// How people sign in is known before anything renders: the demo's switcher, or sign-in.
void loadAuthMode().catch(() => 'password_mfa').then(startTourFromUrl).then(() => createRoot(document.getElementById('root')!).render(
  !signedIn() ? <StrictMode><SignInPage /></StrictMode> :
  <StrictMode>
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <BrowserRouter basename="/app">
          <Routes>
            <Route element={<AppShell />}>
              <Route index element={<QueuePage scope="queue" />} />
              <Route path="all" element={<QueuePage scope="all" />} />
              <Route path="cases/:id" element={<CasePage />} />
              <Route path="cases/:id/audit" element={<AuditPage />} />
              <Route path="customers/:id" element={<CustomerPage />} />
              <Route path="alerts" element={<AlertsPage />} />
              <Route path="alerts/:id" element={<CasePage />} />
              <Route path="alert-intake" element={<AlertIntakePage />} />
              <Route path="integrations" element={<IntegrationsPage />} />
              <Route path="settings/alert-severity" element={<AlertSeverityPage />} />
              <Route path="account-actions" element={<AccountActionsPage />} />
              <Route path="account-actions/:id" element={<AccountActionView />} />
              <Route path="write-back-failures/:id" element={<WriteBackFailurePage />} />
              <Route path="documents" element={<DocumentsPage />} />
              <Route path="documents/:id" element={<DocumentRequestView />} />
              <Route path="document-tasks/:id" element={<DocumentTaskPage />} />
              <Route path="trade-reviews" element={<TradeReviewsPage />} />
              <Route path="trade-reviews/:id" element={<TradeReviewView />} />
              <Route path="settings/trade-rules" element={<TradeRulesPage />} />
              <Route path="agent" element={<AgentPage />} />
              <Route path="backtest" element={<BacktestPage />} />
              <Route path="settings/rules" element={<RulesPage />} />
              <Route path="settings/procedures" element={<ProceduresPage />} />
              <Route path="settings/processors" element={<ProcessorsPage />} />
              <Route path="settings/accounts" element={<AccountsPage />} />
            </Route>
          </Routes>
        </BrowserRouter>
      </TooltipProvider>
    </QueryClientProvider>
  </StrictMode>,
))
