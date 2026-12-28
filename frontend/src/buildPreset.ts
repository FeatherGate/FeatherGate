// Vite defines these for exported builds. Development and direct TS imports
// use the same defaults without depending on a page path or its markup.
declare const __GATEWAY_API_URL__: string
declare const __GATEWAY_MACHINE__: string

export const gatewayURL = typeof __GATEWAY_API_URL__ === 'undefined' ? 'https://api.example.invalid/v1' : __GATEWAY_API_URL__
export const machineLabel = typeof __GATEWAY_MACHINE__ === 'undefined' ? 'server' : __GATEWAY_MACHINE__
