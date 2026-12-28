import { z } from 'zod'

// zod tries `new Function` to see whether it may compile schemas. The managed gateway's page
// policy refuses it, and the browser reports each try as a violation.
z.config({ jitless: true })
