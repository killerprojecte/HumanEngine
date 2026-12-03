## UI Pro Max Stack Guidelines
**Stack:** nuxt-ui | **Query:** admin dashboard navigation responsive
**Source:** stacks/nuxt-ui.csv | **Found:** 4 results

### Result 1
- **Category:** Dashboard
- **Guideline:** Use UDashboardNavbar for top navigation
- **Description:** Responsive dashboard header with sidebar toggle and layout slots
- **Do:** Place UDashboardNavbar in a UDashboardPanel header and use its slots for actions
- **Don't:** Pass unsupported links props or rebuild the responsive toggle
- **Code Good:** <UDashboardNavbar title="Dashboard"><template #right><UButton label="Add"/></template></UDashboardNavbar>
- **Code Bad:** <UDashboardNavbar :links="navLinks"/>
- **Severity:** Low
- **Docs URL:** https://ui.nuxt.com/docs/components/dashboard-navbar
- **Applies To:** nuxt-ui 4.12.0
- **Status:** active
- **Verified At:** 2026-09-21

### Result 2
- **Category:** Links
- **Guideline:** Use to prop for navigation
- **Description:** UButton and ULink support NuxtLink to prop
- **Do:** to="/dashboard" for internal links
- **Don't:** href for internal navigation
- **Code Good:** <UButton to="/dashboard">
- **Code Bad:** <UButton href="/dashboard">
- **Severity:** Medium
- **Docs URL:** https://ui.nuxt.com/docs/components/button
- **Applies To:** nuxt-ui 4.12.0
- **Status:** active
- **Verified At:** 2026-09-21

### Result 3
- **Category:** Layout
- **Guideline:** Use UHeader and UFooter for page layout
- **Description:** Responsive header/footer with built-in mobile menu
- **Do:** UHeader with #default slot for nav UFooter with columns
- **Don't:** Custom header/footer from scratch
- **Code Good:** <UHeader><template #right><UNavigationMenu/></template></UHeader>
- **Code Bad:** <header class="sticky top-0">
- **Severity:** Low
- **Docs URL:** https://ui.nuxt.com/docs/components/header
- **Applies To:** nuxt-ui 4.12.0
- **Status:** active
- **Verified At:** 2026-09-21

### Result 4
- **Category:** Dashboard
- **Guideline:** Use UDashboardSidebar for navigation
- **Description:** Provides collapsible resizable sidebar with mobile support
- **Do:** UDashboardSidebar with header default footer slots
- **Don't:** Custom sidebar implementation
- **Code Good:** <UDashboardSidebar><template #header>...</template></UDashboardSidebar>
- **Code Bad:** <aside class="w-64 border-r">
- **Severity:** Medium
- **Docs URL:** https://ui.nuxt.com/docs/components/dashboard-sidebar
- **Applies To:** nuxt-ui 4.12.0
- **Status:** active
- **Verified At:** 2026-09-21
