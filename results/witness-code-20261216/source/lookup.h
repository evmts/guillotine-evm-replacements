#include <dlfcn.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
typedef void(*hashfn)(const uint8_t*,size_t,uint8_t*);
typedef void(*initfn)(int);
typedef void(*endfn)(uint64_t*);
static hashfn hasher;
static initfn start;
static endfn end;
static int mode = -1;
static int active;
static int begin105(void){
 if(active)abort();
 active=1;
 if(mode<0){
  const char *val=getenv("MODE105");
  if(!val||strlen(val)!=1||val[0]<'0'||val[0]>'3')abort();
  mode=val[0]-'0';
  if(!mode)return 0;
  const char *file=getenv("CODE_HASH105");
  if(!file)abort();
  void *h=dlopen(file,RTLD_LOCAL|RTLD_NOW);
  if(!h)abort();
  start=(initfn)dlsym(h,"start103");
  hasher=(hashfn)dlsym(h,"keccak103");
  end=(endfn)dlsym(h,"end103stats");
  if(!start||!hasher||!end)abort();
 }
 if(mode)start(mode);
 return mode;
}
static void hash105(const uint8_t *p,size_t len,uint8_t *digest){
 if(!active||mode<=0)abort();
 hasher(p,len,digest);
}
static void end105(uint64_t* v){
 if(!active)abort();
 if(mode)end(v);
 active=0;
}
