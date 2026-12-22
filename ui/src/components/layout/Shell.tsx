import { Outlet, useLocation } from 'react-router-dom'
import { Sidebar } from './Sidebar'
import { ErrorBoundary } from './ErrorBoundary'

export function Shell() {
  const location = useLocation()
  return (
    <div className="min-h-screen bg-bg-primary print:min-h-0">
      <a
        href="#main-content"
        className="sr-only focus:not-sr-only focus:absolute focus:z-50 focus:p-3 focus:bg-accent focus:text-white focus:rounded-md focus:m-2 print:hidden"
      >
        Skip to content
      </a>
      <Sidebar />
      <main id="main-content" className="ml-[260px] max-w-[calc(100%-260px)] p-8 print:m-0 print:max-w-none print:p-0">
        <ErrorBoundary key={location.pathname}>
          <Outlet />
        </ErrorBoundary>
      </main>
    </div>
  )
}
