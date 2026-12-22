import { useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react'

type Choice = { value: string; label: string }

// The popup stays in the same shadow tree as its input. Fixed positioning
// lets it extend past the scrolling request form and the sheet's top edge.
export function Dropdown({ label, value, options, onChange }: {
	label: string
	value: string
	options: Choice[]
	onChange: (value: string) => void
}): ReactNode {
	const id = useId()
	const input = useRef<HTMLInputElement>(null)
	const menu = useRef<HTMLSpanElement>(null)
	const [query, setQuery] = useState<string>()
	const [active, setActive] = useState(0)
	const open = query !== undefined
	const selected = options.find(o => o.value === value)
	const search = query?.trim().toLowerCase()
	const items = search ? options.filter(o => o.label.toLowerCase().includes(search)) : options

	function show() {
		setActive(selected ? options.indexOf(selected) : 0)
		setQuery('')
	}

	function choose(item: Choice) {
		setQuery(undefined)
		onChange(item.value)
	}

	useLayoutEffect(() => {
		const field = input.current
		const list = menu.current
		if (!open || !field || !list) return
		const place = () => {
			const rect = field.getBoundingClientRect()
			const below = window.innerHeight - rect.bottom - 12
			const above = rect.top - 12
			const up = below < 240 && above > below
			const width = Math.min(window.innerWidth - 16, Math.max(180, rect.width))
			Object.assign(list.style, {
				width: width + 'px',
				left: Math.min(rect.left, window.innerWidth - width - 8) + 'px',
				maxHeight: Math.min(240, up ? above : below) + 'px',
				top: up ? 'auto' : rect.bottom + 4 + 'px',
				bottom: up ? window.innerHeight - rect.top + 4 + 'px' : 'auto',
			})
		}
		place()
		const root = field.getRootNode()
		const dismiss = (event: Event) => {
			if (event.target instanceof Element && event.target !== field && event.target.contains(field)) setQuery(undefined)
		}
		window.addEventListener('resize', place)
		root.addEventListener('scroll', dismiss, true)
		return () => {
			window.removeEventListener('resize', place)
			root.removeEventListener('scroll', dismiss, true)
		}
	}, [open])

	useLayoutEffect(() => {
		const list = menu.current
		const row = list?.children[active] as HTMLElement | undefined
		if (!list || !row) return
		if (row.offsetTop < list.scrollTop + 4) list.scrollTop = row.offsetTop - 4
		else if (row.offsetTop + row.offsetHeight > list.scrollTop + list.clientHeight - 4) {
			list.scrollTop = row.offsetTop + row.offsetHeight - list.clientHeight + 4
		}
	}, [active, query])

	return (
		<span className="choice">
			<input ref={input} role="combobox" aria-label={label} aria-expanded={open}
				aria-autocomplete="list" aria-controls={open ? id : undefined}
				aria-activedescendant={open && items[active] ? id + '-' + active : undefined}
				autoComplete="off" spellCheck={false}
				value={query ?? selected?.label ?? ''} placeholder={open ? 'Search…' : '—'}
				onClick={() => { if (!open) show() }}
				onFocus={e => e.currentTarget.select()}
				onBlur={() => setQuery(undefined)}
				onChange={e => { setQuery(e.target.value); setActive(0) }}
				onKeyDown={e => {
					if (e.nativeEvent.isComposing) return
					if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
						if (!open) show()
						else if (items.length) setActive((active + (e.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length)
					} else if (e.key === 'Enter') {
						if (!open) show()
						else if (items[active]) choose(items[active])
					} else if (e.key === 'Escape' && open) setQuery(undefined)
					else return
					e.preventDefault()
					e.stopPropagation()
				}}
			/>
			{open && (
				<span ref={menu} className="choices" id={id} role="listbox" aria-label={label + ' options'}
					onMouseDown={e => e.preventDefault()}>
					{items.map((o, i) => (
						<span role="option" id={id + '-' + i} key={o.label} aria-selected={value === o.value}
							data-active={i === active} title={o.label} onClick={() => choose(o)}>
							{o.label}
						</span>
					))}
					{!items.length && <span role="status">No results</span>}
				</span>
			)}
		</span>
	)
}
