import '@testing-library/jest-dom/vitest'
import { afterEach } from 'vitest'
import { resetSessionBinding } from '../lib/session'

// Each test starts like a fresh page load.
afterEach(() => resetSessionBinding())
