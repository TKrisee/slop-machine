/** The `ref` of a box that opens under a button. It is kept outside the components, so it runs once when the box opens, not at every render. */
export const intoView = (el: HTMLElement | null) => el?.scrollIntoView({ block: 'nearest' });
