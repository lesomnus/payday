import { useCallback, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'

// The sandbox entry point is also type-checked without lib.dom.
type Host = HTMLDivElement & {
	readonly shadowRoot: DocumentFragment | null
	attachShadow(options: { mode: 'open' }): DocumentFragment
}

// Reset inherited typography and direction at the boundary. Keep the host
// out of layout even when the page styles every div. The portal retains
// the caller's React context, including the same Payday Provider.
const boundary = `
:host {
	all: initial !important;
	display: contents !important;
	direction: ltr !important;
}
`

export function ShadowSurface({ name, children }: {
	name: 'loading' | 'overlay' | 'devtools'
	children: ReactNode
}): ReactNode {
	const [root, setRoot] = useState<DocumentFragment | null>(null)
	const attach = useCallback((host: Host | null) => {
		// StrictMode may attach the same host twice.
		if (host) setRoot(host.shadowRoot ?? host.attachShadow({ mode: 'open' }))
	}, [])

	return (
		<div ref={attach} data-payday={name}>
			{root && createPortal(<><style>{boundary}</style><div style={{ display: 'contents' }}>{children}</div></>, root)}
		</div>
	)
}
