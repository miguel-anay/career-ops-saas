'use client'

import { useEffect } from 'react'
import { useRouter } from 'next/navigation'
import { isAuthenticated } from '@/lib/auth'
import { currentPath, rememberReturnTo } from '@/lib/return-to'
import { AppSidebar } from '@/components/app-sidebar'
import { SidebarProvider, SidebarInset, SidebarTrigger } from '@/components/ui/sidebar'

export default function AppLayout({ children }: { children: React.ReactNode }) {
  const router = useRouter()

  // Single auth guard for every route in this group (was duplicated per page).
  useEffect(() => {
    if (!isAuthenticated()) {
      // Come back to this page after sign-in (deep links from MCP clients).
      rememberReturnTo(currentPath())
      router.replace('/login')
    }
  }, [router])

  return (
    <SidebarProvider>
      <AppSidebar />
      <SidebarInset>
        <header className="flex h-12 items-center gap-2 border-b px-4">
          <SidebarTrigger />
        </header>
        {children}
      </SidebarInset>
    </SidebarProvider>
  )
}
