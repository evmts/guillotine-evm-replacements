#include <dlfcn.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
typedef int(*lookupfn)(const uint8_t*,size_t,uint8_t*);
typedef void(*initfn)(int,lookupfn);
typedef void(*endfn)(uint64_t*);
static initfn start;
static endfn end;
static int mode = -1;
static int active;
int start104(lookupfn cb){
 if(active||!cb)abort();
 active=1;
 if(mode<0){
  const char *val=getenv("MODE104");
  if(!val||strlen(val)!=1||val[0]<'0'||val[0]>'3')abort();
  mode=val[0]-'0';
  if(!mode)return 0;
  const char *file=getenv("GUILLOTINE_EVMC");
  if(!file||!getenv("GUILLOTINE_EVMC_LIB")||strcmp(file,getenv("GUILLOTINE_EVMC_LIB")))abort();
  void *h=dlopen(file,RTLD_LOCAL|RTLD_NOW);
  if(!h)abort();
  start=(initfn)dlsym(h,"open104");end=(endfn)dlsym(h,"close104");
  if(!start||!end)abort();
 }
 if(mode)start(mode,cb);
 return mode;
}
void stop104(void){
 if(!active)abort();
 if(mode){
  uint64_t v[5]={0};end(v);
  if(v[1]+v[2]!=v[3]||v[0]!=v[3]||(mode==3&&v[1]))abort();
  if(mode==2)fprintf(stderr,"CODE104 %llu %llu %llu %llu %llu\n",v[0],v[1],v[2],v[3],v[4]);
 }
 active=0;
}
