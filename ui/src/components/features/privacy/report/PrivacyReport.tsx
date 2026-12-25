// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { useEffect } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { ApiError } from '../../../../api/client'
import { useDownloadPIIReportCSV, usePIIReport } from '../../../../hooks/usePIIReport'
import type { PIIReport } from '../../../../hooks/usePIIReport'
import { useToast } from '../../../../hooks/useToast'
import { saveBlob } from '../../../../lib/export'
import { parsePeriod } from '../../../../lib/reportPeriod'
import { SESSION_ENDED_MESSAGE } from '../../../../lib/session'
import { Button } from '../../../ui/Button'
import { PageHeader } from '../../../ui/PageHeader'
import { UpgradePrompt } from '../../../ui/UpgradePrompt'
import { LoadError } from '../LoadError'
import { LanguageSwitch } from './LanguageSwitch'
import { LANGUAGE_PARAM, ReportTexts, useReportLanguage } from './locale'
import type { Language, ReportMessages } from './locale'
import { PeriodPicker } from './PeriodPicker'
import { ReportDocument } from './ReportDocument'

/** The browser uses the page title as the file name of a PDF. */
function useDocumentTitle(report: PIIReport | undefined, t: ReportMessages) {
  useEffect(() => {
    if (!report) return
    const previous = document.title
    const { from, to } = report.period
    // The end of the period is exclusive; the title names the last day it includes.
    const last = new Date(Math.max(Date.parse(to) - 1, Date.parse(from))).toISOString()
    document.title = t.page.documentTitle(report.org.name, from.slice(0, 10), last.slice(0, 10))
    return () => {
      document.title = previous
    }
  }, [report, t])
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
  const t = useReportLanguage()
  const chosen = params.get(LANGUAGE_PARAM)
  // The period picker starts over when the dates change, not with the language.
  const dates = new URLSearchParams(params)
  dates.delete(LANGUAGE_PARAM)
  const { data, error, refetch } = usePIIReport(orgId, period)
  const download = useDownloadPIIReportCSV(orgId)
  const { toast } = useToast()
  useDocumentTitle(data, t)

  if (error instanceof ApiError && error.code === 'feature_unavailable') {
    return (
      <div lang={t.lang}>
        <UpgradePrompt
          title={t.page.title}
          description={t.page.upgrade}
          headline={t.page.upgradeHeadline}
          linkLabel={t.page.learnMore}
        />
      </div>
    )
  }

  function chooseLanguage(language: Language) {
    const next = new URLSearchParams(params)
    next.set(LANGUAGE_PARAM, language)
    setParams(next, { replace: true })
  }

  function downloadCSV(range: PIIReport['period']) {
    download.mutate(range, {
      onSuccess: ({ blob, filename }) => {
        saveBlob(blob, filename ?? 'pii-detections.csv')
        toast({ variant: 'success', message: t.page.csvDone })
      },
      onError: (err) =>
        toast({
          variant: 'error',
          message:
            err instanceof ApiError && err.code === 'report_too_large'
              ? t.page.csvTooLarge
              : // The toasts recognize and drop the end of a session by its message.
                err.message === SESSION_ENDED_MESSAGE
                ? err.message
                : t.page.csvFailed(err.message),
        }),
    })
  }

  function body() {
    if (period === null) return null
    if (data) return <ReportDocument report={data} />
    if (error) {
      return (
        <LoadError message={t.page.loadFailed} retryLabel={t.page.retry} onRetry={() => void refetch()} />
      )
    }
    return (
      <div aria-label={t.page.loading} className="space-y-6">
        <div className="h-32 animate-pulse rounded-xl bg-bg-tertiary" />
        <div className="h-64 animate-pulse rounded-xl bg-bg-tertiary" />
      </div>
    )
  }

  const shown = period === null ? undefined : data

  return (
    <div lang={t.lang} className="max-w-4xl print:max-w-none">
      <div className="print:hidden">
        <Link to={backTo} className="mb-3 inline-block text-sm text-accent hover:underline">
          {t.page.back}
        </Link>
        <PageHeader
          title={t.page.title}
          description={t.page.description}
          actions={
            <div className="flex flex-col gap-2 lg:flex-row lg:gap-3">
              <Button className="whitespace-nowrap" disabled={!shown} onClick={() => window.print()}>
                {t.page.print}
              </Button>
              <Button
                variant="secondary"
                className="whitespace-nowrap"
                disabled={!shown}
                loading={download.isPending}
                loadingLabel={t.page.busy}
                onClick={() => shown && downloadCSV(shown.period)}
              >
                {t.page.csv}
              </Button>
            </div>
          }
        />
      </div>
      <div className="mb-6 flex flex-wrap items-start justify-between gap-3 print:hidden">
        <PeriodPicker
          key={dates.toString()}
          params={params}
          period={period}
          onChange={(query) => setParams(chosen === null ? query : { ...query, [LANGUAGE_PARAM]: chosen })}
        />
        <LanguageSwitch language={t.lang} onChange={chooseLanguage} />
      </div>
      <ReportTexts value={t}>{body()}</ReportTexts>
    </div>
  )
}
