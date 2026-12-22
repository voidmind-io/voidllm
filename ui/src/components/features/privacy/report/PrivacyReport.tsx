import { useEffect } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { ApiError } from '../../../../api/client'
import { useDownloadPIIReportCSV, usePIIReport } from '../../../../hooks/usePIIReport'
import type { PIIReport } from '../../../../hooks/usePIIReport'
import { useToast } from '../../../../hooks/useToast'
import { saveBlob } from '../../../../lib/export'
import { parsePeriod } from '../../../../lib/reportPeriod'
import { Button } from '../../../ui/Button'
import { PageHeader } from '../../../ui/PageHeader'
import { UpgradePrompt } from '../../../ui/UpgradePrompt'
import { LoadError } from '../LoadError'
import { PeriodPicker } from './PeriodPicker'
import { ReportDocument } from './ReportDocument'

const TITLE = 'Data protection report'

/** The browser uses the page title as the file name of a PDF. */
function useDocumentTitle(report: PIIReport | undefined) {
  useEffect(() => {
    if (!report) return
    const previous = document.title
    document.title = `${TITLE} - ${report.org.name} - ${report.period.from.slice(0, 10)} to ${report.period.to.slice(0, 10)}`
    return () => {
      document.title = previous
    }
  }, [report])
}

export interface PrivacyReportProps {
  orgId: string
  /** Where the link back to the statistics leads. */
  backTo: string
}

/** Report page of one organization. The caller has checked the role. */
export function PrivacyReport({ orgId, backTo }: PrivacyReportProps) {
  const [params, setParams] = useSearchParams()
  const period = parsePeriod(params)
  const { data, error, refetch } = usePIIReport(orgId, period)
  const download = useDownloadPIIReportCSV(orgId)
  const { toast } = useToast()
  useDocumentTitle(data)

  if (error instanceof ApiError && error.code === 'feature_unavailable') {
    return (
      <UpgradePrompt title={TITLE} description="The data protection report requires a Pro or Enterprise license." />
    )
  }

  function downloadCSV(range: PIIReport['period']) {
    download.mutate(range, {
      onSuccess: ({ blob, filename }) => {
        saveBlob(blob, filename ?? 'pii-detections.csv')
        toast({ variant: 'success', message: 'CSV downloaded.' })
      },
      onError: (err) =>
        toast({
          variant: 'error',
          message:
            err instanceof ApiError && err.code === 'report_too_large'
              ? 'This period has too many rows for one CSV file. Choose a shorter period and try again.'
              : err.message,
        }),
    })
  }

  function body() {
    if (period === null) return null
    if (data) return <ReportDocument report={data} />
    if (error) return <LoadError message="Failed to load the report." onRetry={() => void refetch()} />
    return (
      <div aria-label="Loading report" className="space-y-6">
        <div className="h-32 animate-pulse rounded-xl bg-bg-tertiary" />
        <div className="h-64 animate-pulse rounded-xl bg-bg-tertiary" />
      </div>
    )
  }

  const shown = period === null ? undefined : data

  return (
    <div className="max-w-4xl print:max-w-none">
      <div className="print:hidden">
        <Link to={backTo} className="mb-3 inline-block text-sm text-accent hover:underline">
          Back to privacy statistics
        </Link>
        <PageHeader
          title={TITLE}
          description="For a data protection officer or auditor. Save it as a PDF from the print dialog."
          actions={
            <div className="flex flex-col gap-2 lg:flex-row lg:gap-3">
              <Button className="whitespace-nowrap" disabled={!shown} onClick={() => window.print()}>
                Print / Save as PDF
              </Button>
              <Button
                variant="secondary"
                className="whitespace-nowrap"
                disabled={!shown}
                loading={download.isPending}
                onClick={() => shown && downloadCSV(shown.period)}
              >
                Download CSV
              </Button>
            </div>
          }
        />
      </div>
      <PeriodPicker
        key={params.toString()}
        params={params}
        period={period}
        onChange={(query) => setParams(query)}
      />
      {body()}
    </div>
  )
}
