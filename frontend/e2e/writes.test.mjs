// What the shipped pages do when a write, or the refresh after it, is slow, fails or crosses another
// one. The mock gateway refuses a write based on an outdated revision, as the real one does.
// Register all write cases in one test process. The fixture shares one browser across modules,
// with a fresh context and loopback server for each scenario.
import './writes/records.mjs'
import './writes/confirmed.mjs'
import './writes/keys.mjs'
import './writes/providers.mjs'
import './writes/model-work.mjs'
import './writes/model-details.mjs'
import './writes/model-routes.mjs'
import './writes/settings.mjs'
