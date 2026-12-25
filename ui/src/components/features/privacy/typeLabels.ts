// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

/** Names of the statistics categories of replaced values. */
const labels = {
  NAME: 'Person names',
  ORG: 'Organizations',
  LOCATION: 'Locations',
  EMAIL: 'Email addresses',
  PHONE: 'Phone numbers',
  IBAN: 'IBANs',
  CREDIT_CARD: 'Payment cards',
  TAX_ID: 'Tax IDs',
  IP_ADDRESS: 'IP addresses',
  NATIONAL_ID: 'National IDs',
  CUSTOM: 'Custom terms',
  OTHER: 'Other',
}

export type TypeId = keyof typeof labels

export const TYPE_LABELS: Record<string, string> = labels
