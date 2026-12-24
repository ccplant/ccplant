# ccplant design system

Resource screens use the framework-free styles in `src/design-system/ccplant.css` and the React primitives exported by `@/design-system`.

## Resource page layout

Use `ResourcePageLayout` as the page body below `TopBar`. Pass exactly one `ResourceSidebar` as its `sidebar` and wrap the primary content in `ResourcePageMain`.

The layout contract is intentionally fixed:

- the desktop sidebar is `--cc-resource-sidebar-width` wide (20rem by default) and never shrinks;
- the mobile sidebar becomes an overlay drawer with the same content and closes from its close button, backdrop, or Escape;
- page-level actions live in one `ResourcePageActions` row at the start of `ResourcePageMain`;
- resource lists load automatically; do not add a manual refresh action to the page action row;
- place the single primary create action in that row;
- on desktop the action row stays above the resource list; below 768px it becomes a bottom-right floating action inside the device safe area;
- do not add a second refresh action to the list header or a page-local floating create button.

`FilterOption` is the standard selectable row inside a resource sidebar. It keeps selection, hover, focus, type scale, and descriptions consistent across resource types.

```tsx
<ResourcePageLayout sidebar={
  <ResourceSidebar open={sidebarOpen} onClose={closeSidebar} navigation={<NavigationTabs />} title="フィルタ">
    <FilterOption selected={status === null} title="すべて" onClick={() => setStatus(null)} />
  </ResourceSidebar>
}>
  <ResourcePageMain>
    <ResourcePageActions>
      <button className={actionClass('primary')}>新規作成</button>
    </ResourcePageActions>
    {/* resource list */}
  </ResourcePageMain>
</ResourcePageLayout>
```

Use semantic `--cc-*` tokens for reusable appearance. Page-local literal colors must not redefine the shell, sidebar, action hierarchy, focus state, or responsive behavior.
