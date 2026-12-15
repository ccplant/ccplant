# ccplant design system

Resource screens use the framework-free styles in `src/design-system/ccplant.css` and the React primitives exported by `@/design-system`.

## Resource page layout

Use `ResourcePageLayout` as the page body below `TopBar`. Pass exactly one `ResourceSidebar` as its `sidebar` and wrap the primary content in `ResourcePageMain`.

The layout contract is intentionally fixed:

- the desktop sidebar is `--cc-resource-sidebar-width` wide (20rem by default) and never shrinks;
- the mobile sidebar becomes an overlay drawer with the same content and closes from its close button, backdrop, or Escape;
- page-level actions live in one `ResourcePageActions` row at the start of `ResourcePageMain`;
- place refresh or other non-mutating actions before the single primary create action;
- do not add a second refresh action to the list header or a floating create button on mobile.

`FilterOption` is the standard selectable row inside a resource sidebar. It keeps selection, hover, focus, type scale, and descriptions consistent across resource types.

```tsx
<ResourcePageLayout sidebar={
  <ResourceSidebar open={sidebarOpen} onClose={closeSidebar} navigation={<NavigationTabs />} title="フィルタ">
    <FilterOption selected={status === null} title="すべて" onClick={() => setStatus(null)} />
  </ResourceSidebar>
}>
  <ResourcePageMain>
    <ResourcePageActions>
      <button className={actionClass('secondary')}>更新</button>
      <button className={actionClass('primary')}>新規作成</button>
    </ResourcePageActions>
    {/* resource list */}
  </ResourcePageMain>
</ResourcePageLayout>
```

Use semantic `--cc-*` tokens for reusable appearance. Page-local literal colors must not redefine the shell, sidebar, action hierarchy, focus state, or responsive behavior.
