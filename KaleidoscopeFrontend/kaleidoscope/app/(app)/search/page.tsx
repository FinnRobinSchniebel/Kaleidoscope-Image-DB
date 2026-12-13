
import React from 'react'
import SearchBar from './SearchBar'
import { ScrollArea } from '@radix-ui/react-scroll-area'
import { searchPageCountResults } from '../../../components/api/SearchResults'
import Search from './Search'
import { protectedAPI } from '@/components/api/jwt_apis/protected-api-client'
import { ReadToken } from '@/components/api/get_variables_server'
import AlertPopup from '@/components/KscopeSharedUI/ImageSet/AlertPopup'
import { Toaster } from '@/components/ui/sonner'
import NotificationSystem from '@/components/KscopeSharedUI/notifications/notificationsystem'
import { ProtectedProvider } from '@/components/api/jwt_apis/ProtectedProvider'

type Props = {}

export default async function SearchPage({ }: Props) {

  //gets the token as it is when the page is rendered 
  const token = await ReadToken()




  return (
    <div className='bg-foreground min-h-dvh w-full xl:w-8/10 backdrop-blur-[10px] h-full border-white/20 justify-self-center justify-center text-center text-primary font-bold'>
      <ProtectedProvider token={token}>
        <NotificationSystem>
          <div className='p-10 text-4xl'>Search</div>
          <AlertPopup>

            <Search />

          </AlertPopup>
        </NotificationSystem>
      </ProtectedProvider>
    </div>
  )
}